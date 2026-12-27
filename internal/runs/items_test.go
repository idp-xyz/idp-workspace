package runs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/runs/runstest"
)

// The titles and summaries of run items are an interface: the shell (apps/web/src/runItem.ts), the platform's scripts and a framed app read them
// (ADR-0001 D68). testdata/run_items.json holds one item of every state, as the follower writes it; the shell's test reads the same file. A change of
// the wording shows here first. UPDATE_RUN_ITEMS=1 writes the file again.
const runItemsFile = "testdata/run_items.json"

type runItem struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// The item of a run that waited before the sentence changed (F5): such rows stay as they are, so the shell reads both.
var oldRunItems = []runItem{
	{"awaiting confirmation, the old sentence", "问订单助手 — awaiting confirmation", "The agent wants to call minimal__echo and waits for the run owner's confirmation. It cannot be confirmed in the Workspace yet."},
	{"awaiting confirmation until a time, the old sentence", "问订单助手 — awaiting confirmation", "The agent wants to call minimal__echo and waits for the run owner's confirmation. It cannot be confirmed in the Workspace yet. The request expires at 2999-01-01 09:30:00 UTC; an expired request counts as rejected."},
}

func says(text string) []string {
	delta, _ := json.Marshal(text)
	return []string{`{"type":"TEXT_MESSAGE_START","messageId":"m1"}`, fmt.Sprintf(`{"type":"TEXT_MESSAGE_CONTENT","messageId":"m1","delta":%s}`, delta), `{"type":"TEXT_MESSAGE_END","messageId":"m1"}`}
}

func join(lists ...[]string) (out []string) {
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

func waits(interrupts string) []string {
	return []string{`{"type":"RUN_FINISHED","outcome":{"type":"interrupt","interrupts":[` + interrupts + `]}}`}
}

// asks is an interruption by questions of the agent (D128), as idp-host 1.27.0 sends it.
func asks(call string, questions int, until string) string {
	return fmt.Sprintf(`{"type":"question","toolCallId":%q,"tool":"member__ask","questions":[%s],"expiresAt":%q}`, call,
		strings.TrimSuffix(strings.Repeat(`{"question":"SECRET","type":"choice","options":[{"label":"SECRET 1"},{"label":"SECRET 2"}]},`, questions), ","), until)
}

func TestTheItemOfEveryStateIsTheOneInTheFile(t *testing.T) {
	const surface = `{"type":"ACTIVITY_SNAPSHOT","activityType":"a2ui-surface","content":{}}`
	const until = `"expiresAt":"2999-01-01T09:30:00Z"`
	files := []string{`{"type":"CUSTOM","name":"idp.host/file.delivered","value":{"name":"报价单, 修订.docx"}}`, `{"type":"CUSTOM","name":"idp.host/file.delivered","value":{"name":"清单.xlsx"}}`}
	done := []string{`{"type":"RUN_FINISHED"}`}
	failed := []string{`{"type":"RUN_ERROR","code":"MODEL_ERROR","message":"the provider answered 503"}`}
	r := Run{Tenant: "t1", Workspace: "w1", Subject: "bob", Token: "tok", RunID: "run_1", Title: "问订单助手"}

	started := &items{}
	if err := (&Follower{Store: started}).Started(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	got := []runItem{{"running", started.all()[0].Title, started.all()[0].Summary}}
	for _, c := range []struct {
		name   string
		events []string
	}{
		{"awaiting confirmation until a time", waits(`{"type":"confirmation","tool":"minimal__echo",` + until + `}`)},
		{"awaiting confirmation of two tools", waits(`{"type":"confirmation","tool":"orders__hold"},{"type":"confirmation","tool":"orders__refund"}`)},
		{"awaiting confirmation of a tool without a name", waits(`{"type":"confirmation"}`)},
		{"waiting for input", waits(`{"type":"form"}`)},
		{"waiting for an answer until a time", waits(asks("call_1", 2, "2999-01-01T09:30:00Z"))},
		{"waiting for an answer to one question", waits(`{"type":"question","toolCallId":"call_1","tool":"member__ask","questions":[{"question":"SECRET","type":"text"}]}`)},
		{"awaiting confirmation beside a question", waits(asks("call_1", 1, "2998-01-01T09:30:00Z") + `,{"type":"confirmation","toolCallId":"call_2","tool":"orders__hold",` + until + `}`)},
		{"finished", join(says("Order **1001** waits for customs."), done)},
		{"finished with files", join(files, says("Two files.\n\nPlease check them."), done)},
		{"finished without a text answer", done},
		{"finished with files and without a text answer", join(files, done)},
		{"finished with a surface", join([]string{surface}, done)},
		{"finished with a surface and files", join(files, []string{surface}, done)},
		{"failed with a code", failed},
		{"failed with a code and files", join(files, failed)},
		{"failed with a code of the surface", []string{`{"type":"RUN_ERROR","code":"surface.fetch_failed","message":"the data for this view could not be loaded"}`}},
		{"failed with a code alone", []string{`{"type":"RUN_ERROR","code":"RUN_TIMEOUT"}`}},
		{"failed without a code", []string{`{"type":"RUN_ERROR","message":"something at https://host.internal/v1 broke"}`}},
		{"failed without a word", []string{`{"type":"RUN_ERROR"}`}},
		{"result unavailable", says("half an answer")},
		{"result unavailable with files", files},
	} {
		store := &items{}
		(&Follower{Store: store, Endpoint: host(t, c.events...).URL, MaxWait: time.Second}).Follow(r)
		first := store.all()[0] // of a run that waits: the item of the waiting, before the fake stream runs dry
		got = append(got, runItem{c.name, first.Title, first.Summary})
	}
	// a run idp-host no longer has: the recovery writes it (D73), over an item whose follower was lost
	lost, h := newTable(), runstest.New(t)
	lost.stuck(t, "run_1", stateRunning, "x", nil)
	if _, err := (&Follower{Store: lost, Endpoint: h.URL}).Recover(r, postgres.StuckRun{RunID: "run_1", Title: r.Title + stateRunning, Version: 1}, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(got), "SECRET") {
		t.Errorf("an item holds what the agent asks: %v", got)
	}
	got = append(got, runItem{"result unavailable, the run is gone", lost.get("run_1").Title, lost.get("run_1").Summary})
	got = append(got, oldRunItems...)

	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(got); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_RUN_ITEMS") != "" {
		if err := os.WriteFile(runItemsFile, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(runItemsFile)
	if err != nil {
		t.Fatal(err)
	}
	var want []runItem
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for i := range got {
		if i >= len(want) || got[i] != want[i] {
			t.Errorf("%s: the follower writes\n%q\n%q\nwhich is not in %s", got[i].Name, got[i].Title, got[i].Summary, runItemsFile)
		}
	}
	if len(want) != len(got) {
		t.Errorf("%s holds %d items, the follower writes %d", runItemsFile, len(want), len(got))
	}
}

// fits is what the inbox_items columns take: at most 300 and 4000 characters, UTF-8 without NUL.
func fits(t *testing.T, in postgres.ItemInput) {
	t.Helper()
	for what, s := range map[string]struct {
		text string
		max  int
	}{"title": {in.Title, 300}, "summary": {in.Summary, 4000}} {
		if n := utf8.RuneCountInString(s.text); n > s.max || !utf8.ValidString(s.text) || strings.ContainsRune(s.text, 0) {
			t.Errorf("the %s cannot be stored: %d characters, valid %v: %.40q", what, n, utf8.ValidString(s.text), s.text)
		}
	}
}

// F1: a title too long for the state's suffix is shortened before the suffix is added.
func TestALongTitleIsShortenedBeforeItsSuffix(t *testing.T) {
	s := []struct {
		suffix string
		events []string
	}{
		{" — awaiting confirmation", waits(`{"type":"confirmation","tool":"a__b"}`)}, {" — waiting for input", waits(`{"type":"form"}`)},
		{" — finished", []string{`{"type":"RUN_FINISHED"}`}}, {" — failed", []string{`{"type":"RUN_ERROR","code":"X"}`}}, {" — result unavailable", nil},
	}
	for name, c := range map[string]struct {
		title string
		whole bool // it fits with every suffix, so nothing of it may be lost
	}{
		"200 Chinese characters, a legal action title": {strings.Repeat("单", 200), true},
		"285 ASCII characters":                         {strings.Repeat("a", 285), false},
		"300 ASCII characters":                         {strings.Repeat("a", 300), false},
		"400 Chinese characters":                       {strings.Repeat("单", 400), false},
	} {
		check := func(in postgres.ItemInput, suffix string) {
			t.Helper()
			fits(t, in)
			base, ok := strings.CutSuffix(in.Title, suffix)
			if !ok {
				t.Errorf("%s: the suffix %q is not whole: …%q", name, suffix, in.Title[max(0, len(in.Title)-40):])
			} else if c.whole && base != c.title {
				t.Errorf("%s: %q was shortened for nothing", name, suffix)
			} else if base != c.title && (!strings.HasSuffix(base, "…") || !strings.HasPrefix(c.title, strings.TrimSuffix(base, "…")) || utf8.RuneCountInString(in.Title) != 300) {
				t.Errorf("%s: %q was shortened wrongly", name, suffix)
			}
		}
		r := Run{RunID: "run_1", Token: "tok", Title: c.title}
		started := &items{}
		if err := (&Follower{Store: started}).Started(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		check(started.all()[0], " — running")
		for _, x := range s {
			store := &items{}
			(&Follower{Store: store, Endpoint: host(t, x.events...).URL, MaxWait: time.Second}).Follow(r)
			check(store.all()[0], x.suffix)
		}
	}
}

// F2, F3: whatever the answer holds and wherever it is cut, the summary can be stored.
func TestTheSummaryIsTextTheDatabaseTakes(t *testing.T) {
	for _, pad := range []string{"", "a", "ab"} {
		store := &items{}
		(&Follower{Store: store, Endpoint: host(t, join(says(pad+strings.Repeat("字", 4500)), []string{`{"type":"RUN_FINISHED"}`})...).URL, MaxWait: time.Second}).Follow(Run{RunID: "run_1", Token: "tok", Title: "T"})
		fits(t, store.all()[0])
		if got, want := store.all()[0].Summary, pad+strings.Repeat("字", 3900-len(pad))+"…"; got != want {
			t.Errorf("%q in front: %d characters", pad, utf8.RuneCountInString(got))
		}
	}
	for _, c := range []struct{ said, want string }{{"a\x00b", "ab"}, {"\x00", "The run finished without a text answer."}} {
		store := &items{}
		(&Follower{Store: store, Endpoint: host(t, join(says(c.said), []string{`{"type":"RUN_FINISHED"}`})...).URL, MaxWait: time.Second}).Follow(Run{RunID: "run_1", Token: "tok", Title: "T\x00\xffT"})
		fits(t, store.all()[0])
		if got := store.all()[0]; got.Summary != c.want || got.Title != "TT — finished" {
			t.Errorf("%q: %q %q", c.said, got.Title, got.Summary)
		}
	}
}

// F4: why a run could not be followed is for the log; the member is told that it could not.
func TestTheReasonOfALostFollowIsOnlyInTheLog(t *testing.T) {
	const endpoint = "http://idp-host.internal:8450/%zz" // building the request fails, with the address in the error
	var log bytes.Buffer
	store := &items{}
	(&Follower{Store: store, Endpoint: endpoint, MaxWait: time.Second, Log: slog.New(slog.NewTextHandler(&log, nil))}).Follow(Run{RunID: "run_1", Token: "tok", Title: "T"})
	in := store.all()[0]
	if in.Title != "T — result unavailable" || in.Summary != "The workspace could not follow run run_1." {
		t.Errorf("%q %q", in.Title, in.Summary)
	}
	if raw := string(mustJSON(t, in)); strings.Contains(raw, "idp-host.internal") || strings.Contains(raw, "%zz") {
		t.Errorf("the item holds the error: %s", raw)
	}
	if !strings.Contains(log.String(), "idp-host.internal") || !strings.Contains(log.String(), "run_1") {
		t.Errorf("the log does not say why: %s", log.String())
	}
}

// F6: once the member has decided and the run goes on, the item says so: once, not per event.
func TestTheItemIsRunningAgainAfterTheDecision(t *testing.T) {
	const decided = `{"type":"CUSTOM","name":"idp.host/confirmation.decided","value":{}}`
	titles := func(s *items) (out []string) {
		for _, in := range s.all() {
			out = append(out, strings.TrimPrefix(in.Title, "Ask the order assistant — "))
		}
		return out
	}
	for name, c := range map[string]struct {
		rest []string
		want string
	}{
		"it goes on":                          {join([]string{decided, `{"type":"RUN_STARTED"}`}, says("ok"), []string{`{"type":"RUN_FINISHED"}`}), "[awaiting confirmation running finished]"},
		"it is over at once":                  {[]string{decided, `{"type":"RUN_ERROR","code":"CANCELED"}`}, "[awaiting confirmation failed]"},
		"it waits a second time":              {join([]string{decided, `{"type":"RUN_STARTED"}`}, waits(`{"type":"form"}`)), "[awaiting confirmation running waiting for input result unavailable]"},
		"one of two decided, nothing resumed": {[]string{decided}, "[awaiting confirmation result unavailable]"},
	} {
		s := newResumable(t, false, paused(time.Now().Add(time.Minute)), c.rest)
		s.release()
		store, done := follow(t, s, 300*time.Millisecond)
		if name == "it waits a second time" { // the fake answers every later request with the same events; the ids do not advance, so the follow ends
			waitFor(t, "the second waiting", func() bool { return len(store.all()) >= 3 })
		}
		waitFor(t, name, ended(done))
		if got := fmt.Sprint(titles(store)); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
			continue
		}
		if all := store.all(); strings.Contains(c.want, "running") && (all[1].Summary != "The agent run run_1 has started." || all[1].DueAt != nil) {
			t.Errorf("%s: %+v", name, all[1])
		}
	}
}

// D122: what the member says to a run that waits for their decision confirms nothing: the item goes on waiting, with its due time.
func TestAMessageToAWaitingRunLeavesItsItemWaiting(t *testing.T) {
	const said = `{"type":"CUSTOM","name":"idp.host/message.received","value":{"messageId":"msg_1","content":"use the other account"}}`
	s := newResumable(t, false, paused(time.Now().Add(time.Minute)), []string{said, said})
	s.release()
	store, done := follow(t, s, 200*time.Millisecond)
	waitFor(t, "the follower to end", ended(done))
	all := store.all()
	if len(all) != 2 || !strings.HasSuffix(all[0].Title, stateAwaiting) || all[0].DueAt == nil || !strings.HasSuffix(all[1].Title, stateUnavailable) {
		t.Errorf("%+v", all)
	}
	// the decision, not the message, sets it going again; the message is in no item
	s = newResumable(t, false, paused(time.Now().Add(time.Minute)), join([]string{said, `{"type":"CUSTOM","name":"idp.host/confirmation.decided"}`, `{"type":"RUN_STARTED"}`,
		`{"type":"CUSTOM","name":"idp.host/message.delivered","value":{"messageId":"msg_1","step":2}}`}, says("ok"), []string{`{"type":"RUN_FINISHED"}`}))
	s.release()
	store, done = follow(t, s, time.Second)
	waitFor(t, "the follower to end", ended(done))
	all = store.all()
	if len(all) != 3 || !strings.HasSuffix(all[1].Title, stateRunning) || !strings.HasSuffix(all[2].Title, stateFinished) || all[2].Summary != "ok" || strings.Contains(fmt.Sprintf("%+v", all), "other account") {
		t.Errorf("%+v", all)
	}
}

// D128: an answer to one of two things a run waits for does not set it going: neither the event that tells of the answer nor its result, which
// idp-host writes at once. Any other result does.
func TestAnAnswerBesideAConfirmationLeavesTheItemWaiting(t *testing.T) {
	const answered = `{"type":"CUSTOM","name":"idp.host/question.answered","value":{"toolCallId":"call_1","tool":"member__ask","outcome":"answered"}}`
	until := time.Now().Add(time.Minute)
	result := func(call string) string {
		return `{"type":"TOOL_CALL_RESULT","toolCallId":"` + call + `","messageId":"m","role":"tool","content":"{\"outcome\":\"answered\"}"}`
	}
	both := waits(asks("call_1", 1, until.Format(time.RFC3339Nano)) + fmt.Sprintf(`,{"type":"confirmation","toolCallId":"call_2","tool":"a__b","expiresAt":%q}`, until.Format(time.RFC3339Nano)))
	alone := waits(asks("call_1", 1, until.Format(time.RFC3339Nano)))
	for name, c := range map[string]struct {
		first, rest []string
		want        string
	}{
		"the confirmation still waits":  {both, []string{answered, result("call_1")}, "[awaiting confirmation result unavailable]"},
		"the confirmation is given too": {both, join([]string{answered, result("call_1"), evDecided, evStarted}, says("ok"), []string{evDone}), "[awaiting confirmation running finished]"},
		"nothing else waits":            {alone, join([]string{answered, result("call_1"), evStarted}, says("ok"), []string{evDone}), "[waiting for input running finished]"},
		"the result of another call":    {both, []string{answered, result("call_2")}, "[awaiting confirmation running result unavailable]"},
	} {
		s := newResumable(t, false, join([]string{evStarted}, c.first), c.rest)
		s.release()
		store, done := follow(t, s, 200*time.Millisecond)
		waitFor(t, name, ended(done))
		var got []string
		for _, in := range store.all() {
			got = append(got, strings.TrimPrefix(in.Title, "Ask the order assistant — "))
		}
		if fmt.Sprint(got) != c.want || store.all()[0].DueAt == nil || !store.all()[0].DueAt.Equal(until) {
			t.Errorf("%s: %v, due %v, want %s", name, got, store.all()[0].DueAt, c.want)
		}
	}
}

// D122: a run that went on after an answer, because its member had said something, has two answers and may have told its sources twice: the last ones count.
func TestTheLastAnswerAndTheLastSourcesOfARunCount(t *testing.T) {
	told := func(n int) string {
		return fmt.Sprintf(`{"type":"CUSTOM","name":"idp.host/run.sources","value":{"sources":[{"n":%d,"title":"t","url":"https://a.example/","cited":true}],"unverifiedCitations":[],"droppedInvalid":0}}`, n)
	}
	srv := host(t, join([]string{`{"type":"RUN_STARTED"}`}, says("the first answer"), []string{told(1), `{"type":"CUSTOM","name":"idp.host/message.delivered","value":{"messageId":"msg_1","step":2}}`},
		says("the second answer"), []string{told(2), `{"type":"RUN_FINISHED"}`})...)
	out, err := (&Follower{Endpoint: srv.URL}).read(t.Context(), Run{RunID: "run_1", Token: "tok"}, 0, "", nil)
	if err != nil || out.text != "the second answer" || out.sources == nil || len(out.sources.sources) != 1 || out.sources.sources[0].N != 2 {
		t.Errorf("%+v %v", out, err)
	}
}

// The run is said to go on while it goes on, not when it has ended.
func TestTheItemIsRunningBeforeTheRunEnds(t *testing.T) {
	s := newResumable(t, false, paused(time.Now().Add(time.Minute)), []string{`{"type":"RUN_STARTED"}`})
	store, done := follow(t, s, 200*time.Millisecond)
	waitFor(t, "the awaiting item", func() bool { return len(store.all()) == 1 })
	s.release()
	waitFor(t, "the follower to end", ended(done))
	if all := store.all(); len(all) != 3 || !strings.HasSuffix(all[1].Title, " — running") || !strings.HasSuffix(all[2].Title, " — result unavailable") {
		t.Fatalf("%+v", all)
	}
}
