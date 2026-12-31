// Package runs turns an AgentRun a member started through an action into an inbox item it can read
// (ADR-0001 D11): the item appears when the run is started and is updated with the run's last
// assistant text, or its error, when the run ends. A run that stops for its owner's confirmation is
// shown as awaiting it and followed on until it ends (D18). The workspace relays; idp-host keeps the
// run.
package runs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// Producer is the producer name the workspace uses for its own items.
const Producer = "idp-workspace"

// Items is the part of the store the follower writes.
type Items interface {
	PutItem(ctx context.Context, tenant, workspaceID, producer string, in postgres.ItemInput) (*workspace.InboxItem, bool, error)
}

// Tickets is the part of the store that ends a run's file tickets (D27).
type Tickets interface {
	EndRun(ctx context.Context, tenant, run string, keep time.Duration) error
}

// RunFiles is the part of the store that keeps what the follower learned of the files a run was given (D41): the files idp-host held back
// (their ids), and the host's positions of the attachments the assistant could not open. It reports whether the run's file rows exist.
type RunFiles interface {
	MarkRunFiles(ctx context.Context, tenant, run string, withheld []string, unopenable []int) (found bool, err error)
}

// Follower follows runs on idp-host.
type Follower struct {
	Store Items
	// Files, if set, is told which files of the run idp-host withheld and which attachments it could not open (D41).
	Files RunFiles
	// MarkRetry is how long to wait between the tries to find the run's file rows, which the request that started the run writes just after it
	// started the follower; default one second, five tries.
	MarkRetry time.Duration
	// Tickets, if set, is told when a run has ended, so that its file tickets stop working then and not an hour later
	// (D27). TicketTTL is how long the tickets would have lived, which is how long the end has to be remembered.
	Tickets   Tickets
	TicketTTL time.Duration
	Endpoint  string
	HTTP      *http.Client
	Log       *slog.Logger
	MaxWait   time.Duration // default 10 minutes, used when the run's own deadline cannot be read; time spent awaiting a confirmation does not count (D18)

	// Stuck, if set, finds the items whose follower was lost; RecoverRuns then brings them up to date (D72, D73). Recovery holds its limits.
	Stuck    StuckRuns
	Recovery Recovery
	rounds   rounds
}

// runDeadlineGrace is how long the follower keeps reading after the run's own deadline (D26). A step that
// started before the deadline still finishes its model call and its tool call, and only then does the run
// fail, so the terminal event arrives after deadlineAt.
const runDeadlineGrace = 3 * time.Minute

// Run is one run to follow.
type Run struct {
	Tenant    string
	Workspace string // id
	Subject   string
	Token     string // the credential the run was created with
	RunID     string
	Thread    string // the conversation the run is in, when known: an item of a deleted conversation is not written (H6)
	Title     string // what the member asked for (the action's title)
	Entities  []workspace.Entity
}

// Started puts the "running" item; call it before Follow.
func (f *Follower) Started(ctx context.Context, r Run) error {
	in := f.item(r, stateRunning, startedSummary(r))
	in.Allow = forward(in)
	_, _, err := f.Store.PutItem(ctx, r.Tenant, r.Workspace, Producer, in)
	if deleted(err) {
		return nil
	}
	return err
}

// The state of a run is told by the end of its item's title; the shell (apps/web/src/runItem.ts), the platform's scripts and a framed app read
// the suffixes and the fixed summaries, so they are an interface (D68; testdata/run_items.json).
const (
	stateRunning     = " — running"
	stateAwaiting    = " — awaiting confirmation"
	stateInput       = " — waiting for input"
	stateFinished    = " — finished"
	stateFailed      = " — failed"
	stateUnavailable = " — result unavailable"
)

func startedSummary(r Run) string { return "The agent run " + r.RunID + " has started." }

// surfaceSummary is the item's summary of a run that sent a surface (D45).
const surfaceSummary = "生成了一个界面"

var errNoResume = errors.New("its event stream cannot be resumed after the run's interruption")

// Follow reads the run's events until it ends, then updates the item. A RUN_FINISHED whose outcome
// is an interrupt is not an end: the run waits on idp-host for its owner's decision, so the item says
// so and the follower reads on after the last event. The run is followed until its own deadline (D26),
// or for MaxWait when that deadline cannot be read. A confirmation request moves the bound to the
// request's expiry plus MaxWait, because idp-host resumes the run by then at the latest (an expired
// request counts as rejected). Follow runs detached from the request and logs, never returns, its failures.
func (f *Follower) Follow(r Run) {
	wait := f.MaxWait
	if wait == 0 {
		wait = 10 * time.Minute
	}
	deadline := time.Now().Add(wait)
	if until := f.runDeadline(r); !until.IsZero() {
		if end := until.Add(runDeadlineGrace); end.After(time.Now()) {
			deadline = end
		}
	}
	var out outcome
	var err error
	// D41: what the events say of the run's files is kept as soon as it is read, by a goroutine of its own: the rows may not be there yet, and
	// nothing the inbox shows waits for them
	mk := f.newMarker(r)
	defer mk.stop()
	// F6: once the member has decided, the item says that the run goes on
	var resumed func(event) bool
	for {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		last := out.last
		surface := out.surface
		out, err = f.readWith(ctx, r, last, out.text, out.files, mk.add, resumed)
		out.surface = out.surface || surface
		cancel()
		if err != nil || out.waiting == nil {
			break
		}
		if out.last <= last {
			err = errNoResume
			break
		}
		state, summary, due := awaiting(r, out.waiting)
		f.put(r, state, summary, due, nil)
		waited := out.waiting
		resumed = func(ev event) bool {
			if !goesOn(ev, waited) {
				return false
			}
			f.put(r, stateRunning, startedSummary(r), nil, nil)
			return true
		}
		if latest := latestExpiry(out.waiting); latest.Add(wait).After(deadline) {
			deadline = latest.Add(wait)
		}
	}
	f.finish(r, out, err)
}

// finish writes how a run ended: Follow's last step, and Recover's for a run whose follower was lost. err is why the run could not be followed.
func (f *Follower) finish(r Run, out outcome, err error) {
	// The run has ended (finished or failed, as idp-host says): nothing acts for it any more, so its file tickets end
	// too. Not when the stream could not be followed: the run may still be working.
	if err == nil && f.Tickets != nil {
		keep := f.TicketTTL
		if keep <= 0 {
			keep = time.Hour
		}
		ectx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if eerr := f.Tickets.EndRun(ectx, r.Tenant, r.RunID, keep+time.Minute); eerr != nil && f.Log != nil {
			f.Log.Warn("the run's file tickets were not ended", "run", r.RunID, "error", eerr)
		}
		cancel()
	}
	state, summary := stateFinished, ""
	switch {
	case err != nil:
		// F4: the reason may name an address of the platform; it is for the log
		state, summary = stateUnavailable, "The workspace could not follow run "+r.RunID+"."
		if f.Log != nil {
			f.Log.Warn("the run could not be followed", "run", r.RunID, "error", transport.Cause(err))
		}
	case out.failed:
		// D80: idp-host's words may name an address. Only these are its own words of a failure: an answer is the agent's Markdown and keeps its links
		state, summary = stateFailed, workspace.NoAddress(out.message)
	case out.surface:
		// D45: fixed words; the snapshot's graph and data, and any words beside it, are not copied into the item
		summary = surfaceSummary
	default:
		summary = out.text
		if strings.TrimSpace(storable(summary)) == "" {
			summary = "The run finished without a text answer."
		}
	}
	if len(out.files) > 0 { // the files themselves are in the conversation and among the member's files
		summary = "Files delivered: " + strings.Join(out.files, ", ") + "\n\n" + summary
	}
	// D29: the sources belong to a run that finished. The host sends the event only for a completed run, so a run
	// that failed, was cancelled or hit its time limit has none here, and so has an item whose follow was lost: the
	// workspace does not ask for them with a request of its own, and "result unavailable" says nothing about
	// what the run read.
	var src *sourceSet
	if err == nil && !out.failed {
		src = out.sources
	}
	f.put(r, state, summary, nil, src)
}

func mergeStrings(a, b []string) []string {
	for _, x := range b {
		if !slices.Contains(a, x) {
			a = append(a, x)
		}
	}
	return a
}

func mergeInts(a, b []int) []int {
	for _, x := range b {
		if !slices.Contains(a, x) {
			a = append(a, x)
		}
	}
	slices.Sort(a)
	return a
}

// marker keeps the run's withheld files and unopenable positions, in the background. The rows of the run's files are written by the request that
// started the run, a moment after it started the follower, so a missing row is tried again a few times (MarkRetry apart, five tries). Whatever is
// added meanwhile is written too. Names are the member's: only counts are logged.
type marker struct {
	f          *Follower
	r          Run
	mu         sync.Mutex
	withheld   []string
	unopenable []int
	version    int
	wake       chan struct{}
	quit       chan struct{}
	done       chan struct{}
}

func (f *Follower) newMarker(r Run) *marker {
	m := &marker{f: f, r: r, wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{})}
	if f.Files == nil {
		close(m.done)
		return m
	}
	go m.loop()
	return m
}

// add takes what one pass read; it returns at once.
func (m *marker) add(w []string, u []int) {
	if m.f.Files == nil || (len(w) == 0 && len(u) == 0) {
		return
	}
	m.mu.Lock()
	m.withheld, m.unopenable = mergeStrings(m.withheld, w), mergeInts(m.unopenable, u)
	m.version++
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// stop writes what is left and ends the goroutine; the follower calls it last, after the final inbox item.
func (m *marker) stop() {
	select {
	case <-m.done:
		return
	default:
	}
	close(m.quit)
	<-m.done
}

func (m *marker) loop() {
	defer close(m.done)
	written := 0
	for {
		select {
		case <-m.wake:
		case <-m.quit:
			select { // what was added just before the end is still written
			case <-m.wake:
			default:
				return
			}
		}
		for {
			m.mu.Lock()
			w, u, v := slices.Clone(m.withheld), slices.Clone(m.unopenable), m.version
			m.mu.Unlock()
			if v == written {
				break
			}
			if !m.write(w, u) {
				return
			}
			written = v
		}
	}
}

// write tries until the run's rows exist; false when it gave up or the store failed.
func (m *marker) write(withheld []string, unopenable []int) bool {
	delay := m.f.MarkRetry
	if delay <= 0 {
		delay = time.Second
	}
	for try := 0; try < 5; try++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		found, err := m.f.Files.MarkRunFiles(ctx, m.r.Tenant, m.r.RunID, withheld, unopenable)
		cancel()
		if err != nil {
			if m.f.Log != nil && !deleted(err) {
				m.f.Log.Warn("the run's files were not marked", "run", m.r.RunID, "error", err)
			}
			return false
		}
		if found {
			return true
		}
		time.Sleep(delay)
	}
	if m.f.Log != nil {
		m.f.Log.Warn("the run has no file rows to mark", "run", m.r.RunID, "withheld", len(withheld), "unopenable", len(unopenable))
	}
	return false
}

// deleted reports whether the item was refused because its run (or conversation) was deleted: that is no failure to log (H6).
func deleted(err error) bool {
	var se *postgres.Error
	return errors.As(err, &se) && se.Code == "GONE"
}

// sourceSet is what the follower keeps of the host's idp.host/run.sources event, after checking it.
type sourceSet struct {
	sources    []workspace.RunSource
	unverified []int
	knowledge  []workspace.KnowledgeSource
	unlisted   []int
}

func (f *Follower) put(r Run, state, summary string, due *time.Time, src *sourceSet) {
	in := f.item(r, state, summary)
	in.DueAt = due
	in.Allow = forward(in)
	f.write(r, in, src)
}

func (f *Follower) write(r Run, in postgres.ItemInput, src *sourceSet) {
	if src != nil {
		in.Sources, in.UnverifiedCitations = src.sources, src.unverified
		in.KnowledgeSources, in.UnlistedCitations = src.knowledge, src.unlisted
	}
	if _, _, err := f.Store.PutItem(context.Background(), r.Tenant, r.Workspace, Producer, in); err != nil && f.Log != nil && !deleted(err) {
		f.Log.Warn("run item not put into the inbox", "run", r.RunID, "error", err)
	}
}

// item is the run's item in a state (one of the suffixes above). A long title is shortened before the suffix is added, so the suffix is always
// whole; the limits are characters, as the columns' CHECKs count them (300 and 4000).
func (f *Follower) item(r Run, state, summary string) postgres.ItemInput {
	room := 300 - utf8.RuneCountInString(state)
	title := shorten(storable(r.Title), room, room-1)
	return postgres.ItemInput{Thread: r.Thread, ExternalRef: "run:" + r.RunID, Kind: workspace.ItemRun, Title: title + state, Summary: shorten(storable(summary), 3900, 3900),
		Ref:       workspace.Ref{System: "host", Kind: "run", ID: r.RunID},
		Assignees: workspace.Assignees{Subjects: []string{r.Subject}, Roles: []string{}}, Priority: "normal", Entities: r.Entities}
}

// storable is s without what a text column refuses: NUL, and bytes that are not UTF-8.
func storable(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}

// shorten leaves s of at most limit characters as it is, and cuts a longer one after keep of them, with "…".
func shorten(s string, limit, keep int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:keep]) + "…"
}

// awaiting is the state and summary of a run that waits for its owner, who decides or answers in the conversation; its due time is the earliest
// expiry of what the summary speaks of. What waits beside a confirmation is not named: the confirmation is what the owner must see (D128).
func awaiting(r Run, interrupts []interrupt) (state, summary string, due *time.Time) {
	var tools []string
	confirmations, questions := 0, 0
	for _, in := range interrupts {
		switch in.Type {
		case "confirmation":
			confirmations++
			if in.Tool != "" && !slices.Contains(tools, in.Tool) {
				tools = append(tools, in.Tool)
			}
		case "question":
			questions += len(in.Questions)
		}
	}
	kind, after := "confirmation", "an expired request counts as rejected."
	switch {
	case confirmations > 0:
		what := "a tool"
		if len(tools) > 0 {
			what = strings.Join(tools, ", ")
		}
		state, summary = stateAwaiting, "The agent wants to call "+what+" and waits for the run owner's confirmation in the conversation."
	case questions > 0:
		// D128: how many, never which: what the agent asks stays in the conversation. The suffix is the one there was, because a version that does not
		// know a suffix never writes such an item again.
		what := "1 question"
		if questions > 1 {
			what = strconv.Itoa(questions) + " questions"
		}
		state, summary = stateInput, "The agent asks "+what+" and waits for the run owner's answer in the conversation."
		kind, after = "question", "after that the run goes on without an answer."
	default:
		return stateInput, "The run " + r.RunID + " waits for input that cannot be given in the Workspace.", nil
	}
	for _, in := range interrupts {
		if in.Type == kind && !in.ExpiresAt.IsZero() && (due == nil || in.ExpiresAt.Before(*due)) {
			t := in.ExpiresAt.UTC()
			due = &t
		}
	}
	if due != nil {
		summary += " The request expires at " + due.Format("2006-01-02 15:04:05") + " UTC; " + after
	}
	return state, summary, due
}

// goesOn says whether an event after an interruption means that the run goes on. A decision or an answer does not: a run that asked for two things
// still waits after the first, and idp-host sends RUN_STARTED once none is left; nor does the result of a question, which idp-host writes with the
// answer (D128), nor what the member said to the waiting run (D122: it confirms nothing), nor the run's end.
func goesOn(ev event, waited []interrupt) bool {
	switch ev.Type {
	case "RUN_FINISHED", "RUN_ERROR":
		return false
	case "CUSTOM":
		return ev.Name != "idp.host/confirmation.decided" && ev.Name != "idp.host/question.answered" && ev.Name != "idp.host/message.received"
	case "TOOL_CALL_RESULT":
		return !slices.ContainsFunc(waited, func(in interrupt) bool { return in.Type == "question" && in.ToolCallID == ev.ToolCallID })
	}
	return true
}

func latestExpiry(interrupts []interrupt) time.Time {
	var t time.Time
	for _, in := range interrupts {
		if in.ExpiresAt.After(t) {
			t = in.ExpiresAt
		}
	}
	return t
}

type outcome struct {
	failed  bool
	message string
	text    string
	files   []string    // names of the files the run delivered (idp.host/file.delivered, D23)
	sources *sourceSet  // what the run read (idp.host/run.sources, D29): nil when the stream had none worth keeping
	waiting []interrupt // non-nil: the run stopped for a decision (RUN_FINISHED with an interrupt outcome)
	last    int64       // the id of the last event read
	surface bool        // the run sent an ACTIVITY_SNAPSHOT of activity type a2ui-surface: nothing else of it is read
	// D41, of this pass: the ids of the files idp-host withheld (idp.host/attachment.withheld) and the positions of the attachments it says the
	// assistant could not open (idp.host/attachments.unopenable, refs attachment:N, N in 1..99, at most 10). Nothing else of those events is read.
	withheld   []string
	unopenable []int
}

var (
	fileID        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	attachmentRef = regexp.MustCompile(`^attachment:([1-9][0-9]?)$`)
)

// unopenablePositions reads the refs of the event: only the strings of the form attachment:N, once each, ascending, at most ten.
func unopenablePositions(value json.RawMessage) []int {
	var v struct {
		Refs []any `json:"refs"`
	}
	if json.Unmarshal(value, &v) != nil {
		return nil
	}
	var out []int
	for _, r := range v.Refs {
		s, _ := r.(string)
		if m := attachmentRef.FindStringSubmatch(s); m != nil {
			n, _ := strconv.Atoi(m[1])
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

// interrupt is what the follower reads of one entry of an interrupt outcome (idp-host ADR-0001 D7:
// a tool call that waits for its owner's confirmation; D431: or for their answer, and then only how many questions it asks is read).
type interrupt struct {
	Type       string            `json:"type"`
	ToolCallID string            `json:"toolCallId"`
	Tool       string            `json:"tool"`
	Questions  []json.RawMessage `json:"questions"`
	ExpiresAt  time.Time         `json:"expiresAt"`
}

// event is what is read of one event of a run.
type event struct {
	Type       string          `json:"type"`
	Delta      string          `json:"delta"`
	Message    string          `json:"message"`
	Code       string          `json:"code"`
	Outcome    json.RawMessage `json:"outcome"`
	Name       string          `json:"name"`
	Value      json.RawMessage `json:"value"`
	ToolCallID string          `json:"toolCallId"`
	// of an ACTIVITY_SNAPSHOT only its type: the content is never read here
	ActivityType string `json:"activityType"`
	id           int64  // its place in the run's stream
}

// interrupted returns the interrupts of a RUN_FINISHED outcome ({"type":"interrupt","interrupts":
// [...]}, or the bare string "interrupt"), and nil when the run really finished.
func interrupted(raw json.RawMessage) []interrupt {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "interrupt" {
			return []interrupt{}
		}
		return nil
	}
	var o struct {
		Type       string      `json:"type"`
		Interrupts []interrupt `json:"interrupts"`
	}
	if json.Unmarshal(raw, &o) != nil || o.Type != "interrupt" {
		return nil
	}
	if o.Interrupts == nil {
		return []interrupt{}
	}
	return o.Interrupts
}

// hostError is a request for a run that idp-host did not serve: status is its answer, 0 when there was none.
type hostError struct{ status int }

func (e *hostError) Error() string {
	if e.status == 0 {
		return "idp-host unreachable"
	}
	return fmt.Sprintf("idp-host answered HTTP %d", e.status)
}

// get asks idp-host about the run, with the run's credential; rest is what follows the run's own path.
func (f *Follower) get(ctx context.Context, r Run, rest, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(f.Endpoint, "/")+"/v1/runs/"+url.PathEscape(r.RunID)+rest, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+r.Token)
	hc := f.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, &hostError{}
	}
	return resp, nil
}

// runDeadline reads the run's own deadline (GET /v1/runs/{id}). A zero time means it could not be read,
// and the caller keeps its own bound.
func (f *Follower) runDeadline(r Run) time.Time {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := f.get(ctx, r, "", "application/json")
	if err != nil {
		return time.Time{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return time.Time{}
	}
	var body struct {
		DeadlineAt time.Time `json:"deadlineAt"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) != nil {
		return time.Time{}
	}
	return body.DeadlineAt
}

// read streams GET /v1/runs/{id}/events after event id after (0: from the start) and collects the
// last assistant message, starting from text, the last one read before.
func (f *Follower) read(ctx context.Context, r Run, after int64, text string, files []string) (outcome, error) {
	return f.readWith(ctx, r, after, text, files, nil, nil)
}

// readWith is read that tells note, as soon as it has read one, which files were withheld and which positions are unopenable so far in this pass.
// resumed, if set, is called with the events after an interruption until it says that the run goes on.
func (f *Follower) readWith(ctx context.Context, r Run, after int64, text string, files []string, note func(withheld []string, unopenable []int), resumed func(event) bool) (outcome, error) {
	rest := "/events"
	if after > 0 {
		rest += "?after=" + strconv.FormatInt(after, 10)
	}
	resp, err := f.get(ctx, r, rest, "text/event-stream")
	if err != nil {
		return outcome{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return outcome{}, &hostError{resp.StatusCode}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var data []string
	var current strings.Builder
	var id int64
	out := outcome{text: text, last: after, files: files}
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			continue
		}
		if v, ok := strings.CutPrefix(line, "id:"); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				id = n
			}
			continue
		}
		if line != "" || len(data) == 0 {
			continue
		}
		if id > out.last {
			out.last = id
		}
		var ev event
		raw := strings.Join(data, "\n")
		data = nil
		if json.Unmarshal([]byte(raw), &ev) != nil {
			continue
		}
		ev.id = id
		if resumed != nil && id > after && resumed(ev) {
			resumed = nil
		}
		switch ev.Type {
		case "ACTIVITY_SNAPSHOT":
			out.surface = out.surface || ev.ActivityType == "a2ui-surface"
		case "TEXT_MESSAGE_START":
			current.Reset()
		case "TEXT_MESSAGE_CONTENT":
			current.WriteString(ev.Delta)
		case "TEXT_MESSAGE_END":
			if t := strings.TrimSpace(current.String()); t != "" {
				out.text = t
			}
		case "CUSTOM":
			switch ev.Name {
			case "idp.host/file.delivered":
				var v struct {
					Name string `json:"name"`
				}
				if json.Unmarshal(ev.Value, &v) == nil && v.Name != "" {
					out.files = append(out.files, v.Name)
				}
			case "idp.host/attachment.withheld":
				var v struct {
					Ref string `json:"ref"`
				}
				if json.Unmarshal(ev.Value, &v) == nil && fileID.MatchString(v.Ref) && !slices.Contains(out.withheld, v.Ref) {
					out.withheld = append(out.withheld, v.Ref)
					if note != nil {
						note([]string{v.Ref}, nil)
					}
				}
			case "idp.host/attachments.unopenable":
				out.unopenable = mergeInts(out.unopenable, unopenablePositions(ev.Value))
				if note != nil {
					note(nil, unopenablePositions(ev.Value))
				}
			case "idp.host/run.sources":
				// D29: the host's list is read again here, field by field, before anything is kept; the last
				// event wins (the host sends a second one when the run went on after an answer), and one with nothing valid in it leaves no sources
				out.sources = nil
				srcs, unverified, _ := workspace.ParseRunSources(ev.Value)
				know, _ := workspace.ParseKnowledgeSources(ev.Value)
				unlisted := workspace.ParseUnlistedCitations(ev.Value)
				if len(srcs) > 0 || len(unverified) > 0 || len(know) > 0 || len(unlisted) > 0 {
					out.sources = &sourceSet{sources: srcs, unverified: unverified, knowledge: know, unlisted: unlisted}
				}
			}
		case "RUN_FINISHED":
			out.waiting = interrupted(ev.Outcome)
			return out, nil
		case "RUN_ERROR":
			out.failed = true
			out.message = strings.TrimSpace(ev.Code + " " + ev.Message)
			return out, nil
		}
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	return out, fmt.Errorf("the event stream ended before the run did")
}
