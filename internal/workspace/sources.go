package workspace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The web sources of a finished run (ADR-0001 D29). idp-host (its D49) records what a run's outward tools
// returned and sends it in the run's event stream; the workspace re-checks every field before it stores or
// shows it, because a title and an address come from a web page and the stream is the host's word, not the
// page's.
const (
	// MaxRunSources is how many sources an item keeps (the host's own limit).
	MaxRunSources = 100
	// MaxSourceNumber bounds n: idp-web numbers by caller and never wraps, so the bound is large (idp-host D49-2).
	MaxSourceNumber = 999_999
	// MaxUnverified bounds the numbers an answer may cite that are no source.
	MaxUnverified = 100
	// MaxCitationNumber is the largest unverified or unlisted number (idp.telos.host 1.13.0: the thread's counter).
	MaxCitationNumber = 999_999
	// the bounds of a knowledge source's fields (idp.telos.host 1.13.0 KnowledgeSource)
	MaxDocumentID      = 128
	MaxKnowledgeWhere  = 1000
	MaxKnowledgeSource = 64
	// MaxSourceURL is the longest address kept, in bytes.
	MaxSourceURL = 2048
	// MaxSourceTitle is the longest title kept, in characters; a longer one is cut and ends with an ellipsis.
	MaxSourceTitle = 300
	// maxRawSources bounds the work done on one event, however large the stream's entry is.
	maxRawSources = 1000
)

// RunSource is one web page the run read or found (contract idp.telos.workspace 1.3.0). The title is untrusted
// text from the page: it is kept as data and shown as plain text only.
type RunSource struct {
	N         int        `json:"n"`
	Title     string     `json:"title"`
	URL       string     `json:"url"`
	FetchedAt *time.Time `json:"fetchedAt,omitempty"`
	SHA256    string     `json:"sha256,omitempty"`
	// WebN is idp-web's own number for the address, kept for audit only (1.13.0); N is the thread's number
	WebN  int  `json:"webN,omitempty"`
	Cited bool `json:"cited"`
}

// KnowledgeSource is one passage of a document the run was given a number for (idp.telos.host 1.13.0, D32). N comes
// from the same counter as a web source's N, so the two lists never share a number. Title, Where and Source are
// untrusted text: kept as data, shown as plain text only. There is no address: opening a document is the knowledge
// page's business.
type KnowledgeSource struct {
	N          int    `json:"n"`
	Title      string `json:"title"`
	DocumentID string `json:"documentId"`
	Where      string `json:"where,omitempty"`
	Source     string `json:"source,omitempty"`
	Cited      bool   `json:"cited"`
	// Locator is where in the document the passage is, as idp-cmi's ContextItem.locator (idp.telos.host 1.14.0, D101); nil for a
	// run recorded before 1.14.0 and for one whose locator is not valid.
	Locator *SourceLocator `json:"locator,omitempty"`
}

// The bounds of a locator (idp.telos.host 1.14.0 SourceLocator, which are idp-cmi's bounds for the locator of POST /v1/context/read).
const (
	MaxLocatorHeadings = 16
	MaxLocatorString   = 500 // bytes
	MaxLocatorPage     = 1 << 30
	// MaxLocatorBytes is the most a locator may take once written as JSON: the contract allows more (sixteen headings of 500 bytes),
	// but an item keeps up to a hundred knowledge sources in one column of at most 1 MiB, and a place that long is not a place a reader
	// can use. A locator over it is left out and the source falls back to its `where`.
	MaxLocatorBytes = 2048
)

var locatorRange = regexp.MustCompile(`^[A-Z]{1,3}[0-9]+:[A-Z]{1,3}[0-9]+$`)

// SourceLocator is the structured place of a knowledge passage (idp.telos.host 1.14.0 SourceLocator).
// Its strings are the document's own words, kept exactly as given (a cleaned heading would no longer equal the one in idp-cmi's
// outline, which is what the locator is compared with) and shown only as text.
type SourceLocator struct {
	Headings []string `json:"headings,omitempty"`
	Page     int      `json:"page,omitempty"`
	Slide    int      `json:"slide,omitempty"`
	Sheet    string   `json:"sheet,omitempty"`
	Range    string   `json:"range,omitempty"`
	Table    string   `json:"table,omitempty"`
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// CleanSourceTitle makes a page's title safe to keep and to show as text: invalid UTF-8 is replaced, line breaks,
// tabs and the other space characters become one space, control and format characters (which include the
// bidirectional overrides and isolates, zero-width characters and the byte order mark) are removed, runs of
// spaces collapse, and a title longer than MaxSourceTitle characters is cut so that it ends with an ellipsis and
// is MaxSourceTitle characters long.
func CleanSourceTitle(s string) string { return cleanText(s, MaxSourceTitle) }

// cleanText is CleanSourceTitle with its own bound.
func cleanText(s string, max int) string {
	var b strings.Builder
	runes, space := 0, false
	more := false
	for _, r := range strings.ToValidUTF8(s, "�") {
		switch {
		case unicode.IsSpace(r) || r == ' ' || r == ' ':
			space = true
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		}
		if runes >= max+1 { // enough to know it is too long
			more = true
			break
		}
		if space && runes > 0 {
			b.WriteByte(' ')
			runes++
		}
		space = false
		b.WriteRune(r)
		runes++
	}
	out := b.String()
	if runes > max || more {
		out = string([]rune(out)[:max-1]) + "…"
	}
	return out
}

// ValidSourceURL reports why an address is not one the workspace keeps: it must be an absolute http or https
// address of at most MaxSourceURL bytes, with a host, without user information, and without whitespace, control
// or format characters. The scheme is the whole defence against javascript: and data: links, so it is checked on
// the parsed address, never by a prefix of the text.
func ValidSourceURL(raw string) error {
	if raw == "" || len(raw) > MaxSourceURL {
		return fmt.Errorf("the address is empty or longer than %d bytes", MaxSourceURL)
	}
	if !utf8.ValidString(raw) {
		return fmt.Errorf("the address is not UTF-8")
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ' {
			return fmt.Errorf("the address has whitespace or a control character")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("the address does not parse")
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return fmt.Errorf("the scheme is not http or https")
	}
	if u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return fmt.Errorf("the address has no host, or carries user information")
	}
	return nil
}

// Valid is what a source must be before it is stored: ParseRunSources produces only such sources, and the store
// checks them again, so no other producer's path can put an unchecked one into an item.
func (s RunSource) Valid() error {
	switch {
	case s.N < 1 || s.N > MaxSourceNumber:
		return fmt.Errorf("source number %d is out of range", s.N)
	case len(s.Title) > 4*MaxSourceTitle || utf8.RuneCountInString(s.Title) > MaxSourceTitle || CleanSourceTitle(s.Title) != s.Title:
		return fmt.Errorf("source %d: the title is not clean text of at most %d characters", s.N, MaxSourceTitle)
	case s.SHA256 != "" && !sha256Hex.MatchString(s.SHA256):
		return fmt.Errorf("source %d: sha256 is not 64 lowercase hex digits", s.N)
	case s.WebN < 0 || s.WebN > MaxSourceNumber:
		return fmt.Errorf("source %d: webN is out of range", s.N)
	}
	if err := ValidSourceURL(s.URL); err != nil {
		return fmt.Errorf("source %d: %v", s.N, err)
	}
	return nil
}

// ValidRunSources checks the sources and the unverified numbers of an item: numbers unique and ascending, at most
// MaxRunSources sources and MaxUnverified numbers.
func ValidRunSources(sources []RunSource, unverified []int) error {
	if len(sources) > MaxRunSources {
		return fmt.Errorf("at most %d sources", MaxRunSources)
	}
	prev := 0
	for _, s := range sources {
		if err := s.Valid(); err != nil {
			return err
		}
		if s.N <= prev {
			return fmt.Errorf("source numbers must be unique and ascending")
		}
		prev = s.N
	}
	return validNumbers("unverified citations", unverified)
}

func validNumbers(what string, nums []int) error {
	if len(nums) > MaxUnverified {
		return fmt.Errorf("at most %d %s", MaxUnverified, what)
	}
	prev := 0
	for _, n := range nums {
		if n < 1 || n > MaxCitationNumber || n <= prev {
			return fmt.Errorf("%s must be unique, ascending numbers from 1 to %d", what, MaxCitationNumber)
		}
		prev = n
	}
	return nil
}

// Valid is what a knowledge source must be before it is stored.
func (k KnowledgeSource) Valid() error {
	switch {
	case k.N < 1 || k.N > MaxSourceNumber:
		return fmt.Errorf("knowledge source number %d is out of range", k.N)
	case cleanText(k.Title, MaxSourceTitle) != k.Title || len(k.Title) > 4*MaxSourceTitle:
		return fmt.Errorf("knowledge source %d: the title is not clean text of at most %d characters", k.N, MaxSourceTitle)
	case cleanText(k.Where, MaxKnowledgeWhere) != k.Where || len(k.Where) > 4*MaxKnowledgeWhere:
		return fmt.Errorf("knowledge source %d: where is not clean text of at most %d characters", k.N, MaxKnowledgeWhere)
	case cleanText(k.Source, MaxKnowledgeSource) != k.Source || len(k.Source) > 4*MaxKnowledgeSource:
		return fmt.Errorf("knowledge source %d: source is not clean text of at most %d characters", k.N, MaxKnowledgeSource)
	case !validDocumentID(k.DocumentID):
		return fmt.Errorf("knowledge source %d: the document id is empty, too long or has whitespace or control characters", k.N)
	case k.Locator != nil && k.Locator.Valid() != nil:
		return fmt.Errorf("knowledge source %d: %v", k.N, k.Locator.Valid())
	}
	return nil
}

func validDocumentID(id string) bool {
	if id == "" || !utf8.ValidString(id) || utf8.RuneCountInString(id) > MaxDocumentID {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// ValidRunEvidence checks everything an item keeps of a run: its web sources and unverified numbers
// (ValidRunSources), its knowledge sources (unique ascending numbers, at most MaxRunSources) and its unlisted
// numbers. The same number in the web list and in the knowledge list is the host's fault and is not resolved
// here: both are kept as given and the page shows the number flagged.
func ValidRunEvidence(sources []RunSource, unverified []int, knowledge []KnowledgeSource, unlisted []int) error {
	if err := ValidRunSources(sources, unverified); err != nil {
		return err
	}
	if len(knowledge) > MaxRunSources {
		return fmt.Errorf("at most %d knowledge sources", MaxRunSources)
	}
	prev := 0
	for _, k := range knowledge {
		if err := k.Valid(); err != nil {
			return err
		}
		if k.N <= prev {
			return fmt.Errorf("knowledge source numbers must be unique and ascending")
		}
		prev = k.N
	}
	return validNumbers("unlisted citations", unlisted)
}

// ParseKnowledgeSources reads the knowledgeSources of the host's idp.host/run.sources event the way
// ParseRunSources reads the web ones: an entry that is not wholly valid is dropped, a number given twice keeps its
// first entry, the rest are ordered by n and cut to MaxRunSources. Text fields are cleaned and cut, never rejected.
func ParseKnowledgeSources(raw json.RawMessage) (sources []KnowledgeSource, dropped int) {
	var v struct {
		K []json.RawMessage `json:"knowledgeSources"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return nil, 0
	}
	seen := map[int]bool{}
	for i, entry := range v.K {
		if i >= maxRawSources {
			dropped += len(v.K) - i
			break
		}
		k, ok := parseKnowledge(entry)
		if !ok || seen[k.N] {
			dropped++
			continue
		}
		seen[k.N] = true
		sources = append(sources, k)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].N < sources[j].N })
	if len(sources) > MaxRunSources {
		dropped += len(sources) - MaxRunSources
		sources = sources[:MaxRunSources]
	}
	return sources, dropped
}

func parseKnowledge(raw json.RawMessage) (KnowledgeSource, bool) {
	var e struct {
		N     json.RawMessage `json:"n"`
		Title json.RawMessage `json:"title"`
		Doc   json.RawMessage `json:"documentId"`
		Where json.RawMessage `json:"where"`
		Src   json.RawMessage `json:"source"`
		Cited json.RawMessage `json:"cited"`
		Loc   json.RawMessage `json:"locator"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return KnowledgeSource{}, false
	}
	var k KnowledgeSource
	var ok bool
	if k.N, ok = wholeNumber(e.N); !ok || k.N < 1 || k.N > MaxSourceNumber {
		return KnowledgeSource{}, false
	}
	var title string
	if e.Title == nil || json.Unmarshal(e.Title, &title) != nil {
		return KnowledgeSource{}, false
	}
	k.Title = cleanText(title, MaxSourceTitle)
	if json.Unmarshal(e.Doc, &k.DocumentID) != nil || !validDocumentID(k.DocumentID) {
		return KnowledgeSource{}, false
	}
	if optional(e.Where) {
		var w string
		if json.Unmarshal(e.Where, &w) != nil {
			return KnowledgeSource{}, false
		}
		k.Where = cleanText(w, MaxKnowledgeWhere)
	}
	if optional(e.Src) {
		var w string
		if json.Unmarshal(e.Src, &w) != nil {
			return KnowledgeSource{}, false
		}
		k.Source = cleanText(w, MaxKnowledgeSource)
	}
	if optional(e.Cited) && json.Unmarshal(e.Cited, &k.Cited) != nil {
		return KnowledgeSource{}, false
	}
	if optional(e.Loc) {
		k.Locator = parseLocator(e.Loc)
	}
	return k, true
}

// ParseUnlistedCitations reads unlistedCitations: whole numbers from 1 to MaxCitationNumber, unique, ascending, at
// most MaxUnverified; anything else is left out.
func ParseUnlistedCitations(raw json.RawMessage) []int {
	var v struct {
		U []json.RawMessage `json:"unlistedCitations"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return citationNumbers(v.U)
}

func citationNumbers(in []json.RawMessage) (out []int) {
	have := map[int]bool{}
	for _, e := range in {
		n, ok := wholeNumber(e)
		if !ok || n < 1 || n > MaxCitationNumber || have[n] || len(have) >= MaxUnverified {
			continue
		}
		have[n] = true
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// ParseRunSources reads the value of the host's idp.host/run.sources event and keeps what is valid: an entry
// that is not wholly valid is dropped (never repaired, except that the title is cleaned and cut), a number given
// twice keeps its first entry, the rest are ordered by n and cut to MaxRunSources, and the unverified numbers
// are kept when they are integers from 1 to MaxCitationNumber (unique, ascending, at most MaxUnverified).
// dropped counts the entries left out. A value that is not an object yields nothing.
func ParseRunSources(raw json.RawMessage) (sources []RunSource, unverified []int, dropped int) {
	var v struct {
		Sources []json.RawMessage `json:"sources"`
		Unverif []json.RawMessage `json:"unverifiedCitations"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return nil, nil, 0
	}
	seen := map[int]bool{}
	for i, entry := range v.Sources {
		if i >= maxRawSources {
			dropped += len(v.Sources) - i
			break
		}
		s, ok := parseSource(entry)
		if !ok || seen[s.N] {
			dropped++
			continue
		}
		seen[s.N] = true
		sources = append(sources, s)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].N < sources[j].N })
	if len(sources) > MaxRunSources {
		dropped += len(sources) - MaxRunSources
		sources = sources[:MaxRunSources]
	}
	unverified = citationNumbers(v.Unverif)
	return sources, unverified, dropped
}

// wholeNumber reads a JSON integer; 1.5, 1e2, "3" and null are not whole numbers.
func wholeNumber(raw json.RawMessage) (int, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > 9 {
		return 0, false
	}
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	if len(raw) > 1 && raw[0] == '0' {
		return 0, false
	}
	return n, true
}

func parseSource(raw json.RawMessage) (RunSource, bool) {
	var e struct {
		N         json.RawMessage `json:"n"`
		Title     json.RawMessage `json:"title"`
		URL       json.RawMessage `json:"url"`
		FetchedAt json.RawMessage `json:"fetchedAt"`
		SHA256    json.RawMessage `json:"sha256"`
		WebN      json.RawMessage `json:"webN"`
		Cited     json.RawMessage `json:"cited"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return RunSource{}, false
	}
	var s RunSource
	var ok bool
	if s.N, ok = wholeNumber(e.N); !ok || s.N < 1 || s.N > MaxSourceNumber {
		return RunSource{}, false
	}
	var title string
	if json.Unmarshal(e.Title, &title) != nil || e.Title == nil || string(e.Title) == "null" {
		return RunSource{}, false
	}
	s.Title = CleanSourceTitle(title)
	if json.Unmarshal(e.URL, &s.URL) != nil || ValidSourceURL(s.URL) != nil {
		return RunSource{}, false
	}
	if optional(e.FetchedAt) {
		var at time.Time
		if json.Unmarshal(e.FetchedAt, &at) != nil { // RFC 3339, as time.Time requires
			return RunSource{}, false
		}
		at = at.UTC()
		s.FetchedAt = &at
	}
	if optional(e.SHA256) {
		if json.Unmarshal(e.SHA256, &s.SHA256) != nil || !sha256Hex.MatchString(s.SHA256) {
			return RunSource{}, false
		}
	}
	if optional(e.WebN) {
		if s.WebN, ok = wholeNumber(e.WebN); !ok || s.WebN < 1 || s.WebN > MaxSourceNumber {
			return RunSource{}, false
		}
	}
	if optional(e.Cited) && json.Unmarshal(e.Cited, &s.Cited) != nil {
		return RunSource{}, false
	}
	return s, true
}

// optional is true for a field that is present with a value: absent, null and "" all mean "not given".
func optional(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return t != "" && t != "null" && t != `""`
}

func locatorString(s string) bool {
	return s != "" && len(s) <= MaxLocatorString && utf8.ValidString(s) && !strings.ContainsRune(s, 0) // NUL cannot be stored in a jsonb text
}

// Valid is what a locator must be before it is stored: at least one field, the contract's bounds, and no NUL.
func (l SourceLocator) Valid() error {
	if l.Page < 0 || l.Page > MaxLocatorPage || l.Slide < 0 || l.Slide > MaxLocatorPage {
		return fmt.Errorf("the locator's page or slide is out of range")
	}
	if len(l.Headings) > MaxLocatorHeadings {
		return fmt.Errorf("the locator has more than %d headings", MaxLocatorHeadings)
	}
	for _, h := range l.Headings {
		if !locatorString(h) {
			return fmt.Errorf("a heading of the locator is empty, too long or not text")
		}
	}
	for _, v := range []string{l.Sheet, l.Table} {
		if v != "" && !locatorString(v) {
			return fmt.Errorf("the locator's sheet or table is too long or not text")
		}
	}
	if l.Range != "" && !locatorRange.MatchString(l.Range) {
		return fmt.Errorf("the locator's range is not like A12:F40")
	}
	if len(l.Headings) == 0 && l.Page == 0 && l.Slide == 0 && l.Sheet == "" && l.Range == "" && l.Table == "" {
		return fmt.Errorf("the locator has no field")
	}
	if b, err := json.Marshal(l); err != nil || len(b) > MaxLocatorBytes {
		return fmt.Errorf("the locator is longer than %d bytes", MaxLocatorBytes)
	}
	return nil
}

// positiveInt reads a JSON integer from 1 to MaxLocatorPage ("3", 1.5, 1e2 and null are not).
func positiveInt(raw json.RawMessage) (int, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > 10 || raw[0] == '0' {
		return 0, false
	}
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, n >= 1 && n <= MaxLocatorPage
}

// parseLocator reads a locator the way the contract defines it; anything else (an unknown field, a wrong type, out of bounds) is
// not a locator and yields nil: the source stays, without one.
func parseLocator(raw json.RawMessage) *SourceLocator {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	var l SourceLocator
	for k, v := range m {
		var ok bool
		switch k {
		case "headings":
			ok = json.Unmarshal(v, &l.Headings) == nil && l.Headings != nil
		case "page":
			l.Page, ok = positiveInt(v)
		case "slide":
			l.Slide, ok = positiveInt(v)
		case "sheet":
			ok = json.Unmarshal(v, &l.Sheet) == nil
		case "range":
			ok = json.Unmarshal(v, &l.Range) == nil
		case "table":
			ok = json.Unmarshal(v, &l.Table) == nil
		}
		if !ok {
			return nil
		}
	}
	if l.Valid() != nil {
		return nil
	}
	return &l
}
