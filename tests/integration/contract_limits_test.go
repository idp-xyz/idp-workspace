package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Every limit the contract declares for something a caller writes is enforced where it is written (ADR-0001 D91). The contract is the judge: the
// cases come from api/contracts/schema.json, each one is first shown to the contract itself, and then sent to the real API over a real PostgreSQL.
//
// What is written by hand: which route writes which fields of which definition (writes), what no caller writes (notWritten), examples for each
// pattern (patterns), and where the server differs on purpose (differences). A field, a definition, a pattern or a kind of limit the contract gains
// and these do not know is an error; a length, a number of items or a list of values it gains is tested as it stands.

// ---- the tables ----

// write is one route that writes fields of a definition of the contract.
type write struct {
	route  string
	def    string
	fields []string // what the caller gives; every other property of def must be in filled
	filled []string // what the server fills in
	// bases are bodies with every writable field present, one per variant (a manifest per kind of target). Each call gives a new one.
	bases []func() map[string]any
	send  func(body map[string]any) (int, map[string]any)
	// answer is the definition the answer to an accepted body must follow ("" = it is another system's)
	answer string
	// unknown: what names nothing the caller sees is answered with 404 here, whatever its shape
	unknown bool
}

// notWritten: the definitions of which no caller writes a field, and why.
var notWritten = map[string]string{
	"AppRelease": "made by the server from an AppManifest", "Installation": "the app and the version name a release that exists; the configuration follows the app's own schema",
	"Invocation": "the app, the action and the item name what exists; the input is kept as a digest", "Problem": "an answer", "BridgeMessage": "between a page and its frame, never sent here",
	"MemberFile": "the name comes with the bytes and is made safe and cut, never refused (its description says so)", "RunSource": "from idp-host, checked by ValidRunEvidence",
	"KnowledgeSource": "from idp-host, checked by ValidRunEvidence", "SourceLocator": "from idp-host, checked by ValidRunEvidence",
	"Connection": "an answer", "ConnectionAccount": "an answer", "ConnectionList": "an answer", "ConnectionAuthorization": "an answer", "ConnectionResult": "an answer",
	"KnowledgeBase": "an answer", "KnowledgeBaseList": "an answer", "ConversationDeletion": "an answer", "Erasure": "an answer", "ErasureDomain": "an answer",
	"ScheduleFiring": "an answer", "ScheduleList": "an answer", "ScheduleFirings": "an answer", "ScheduleGrant": "an answer", "ScheduleGrantStart": "an answer", "ScheduleOverview": "an answer", "ScheduleMember": "an answer", "ScheduleAdminView": "an answer",
}

// differences: what the contract refuses and the server takes, on purpose. The key is what a case is called. Each must come up, and what is
// answered must follow the contract all the same. Nothing else may differ.
var differences = map[string]string{
	"PUT context: #/$defs/WorkContext/properties/itemId: upper case": "a UUID in upper case names the same item: it is stored in lower case",
	"PUT context: #/$defs/WorkContext/properties/app: empty":         leftOut,
	"PUT context: #/$defs/WorkContext/properties/itemId: empty":      leftOut,
	"POST inbox/items: #/$defs/InboxItem/properties/priority: empty": leftOut,
	"a list: null": "a list that is null or missing (capabilities, actions) is an empty one, and is stored as []",
	"POST inbox/close, withdrawn: #/$defs/Resolution/properties/outcome: minLength": "idp-eer withdraws with an empty outcome: it is stored as withdrawn",
}

const leftOut = "an optional value that is empty is one not given: a producer that sends its zero value must not be stalled. Nothing (or the default) is stored"

// patterns: what follows each pattern of the contract and what does not. grow gives a value of n characters that follows it; many are different values that
// a list takes together, where any others would not do.
var patterns = map[string]struct {
	good, bad []string
	grow      func(n int) string
	many      []any
}{
	`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`:  {good: []string{"q", strings.Repeat("q", 64)}, bad: []string{"", strings.Repeat("q", 65), "Q", "q-", "-q", "q.r", "单", "q\n"}},
	`^[a-z0-9]([a-z0-9.-]{0,62}[a-z0-9])?$`: {good: []string{"q", "q.r-s", strings.Repeat("q", 64)}, bad: []string{"", strings.Repeat("q", 65), "Q", "q.", ".q", "q r", "q\n"}},
	`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`: {good: []string{"0.0.1", "10.20.30-rc.1"}, bad: []string{"", "1.2", "01.2.3", "1.2.3+b", "v1.2.3", "1.2.3-", "1.2.3\n"},
		grow: func(n int) string { return "1.0.0-" + strings.Repeat("a", n-6) }},
	`^(https://|http://(localhost|127\.0\.0\.1|\[::1\])(:[0-9]+)?/?)[^\s#]*$`: {
		good: []string{"https://a.example", "https://a.example/单?q=1", "http://localhost:8080/x", "http://127.0.0.1", "http://[::1]:3000/x"},
		bad: []string{"", "/x", "http://a.example/", "ftp://a.example/", "javascript:alert(1)", "https://a.example/a b", "https://a.example/a\tb", "https://a.example/a\n", "https://a.example/#",
			"https://a.example/x#y", "HTTPS://a.example/", "Http://localhost/"},
		grow: func(n int) string { return "https://a.example/" + strings.Repeat("单", n-18) }},
	`^(eer|host|cmi|external|app:[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)$`: {good: []string{"eer", "host", "cmi", "external", "app:q", "app:" + strings.Repeat("q", 64)}, bad: []string{"", "erp", "EER", "app:", "app:Q", "app:" + strings.Repeat("q", 65), "eer\n"}},
	`^[a-z][a-z0-9_.-]{0,63}$`:                      {good: []string{"q", "q_r.s-t9", strings.Repeat("q", 64)}, bad: []string{"", "9q", "Q", "q r", strings.Repeat("q", 65), "q\n"}},
	`^/[A-Za-z0-9_/-]{1,64}$`:                       {good: []string{"/q", "/" + strings.Repeat("Q", 64)}, bad: []string{"", "/", "q", "/q.r", "/单", "/" + strings.Repeat("q", 65), "/q\n"}},
	`^([01][0-9]|2[0-3]):[0-5][0-9]$`:               {good: []string{"00:00", "09:30", "23:59"}, bad: []string{"", "24:00", "9:00", "09:60", "09:00:00", "0900", "09:00\n"}, many: []any{"08:00", "10:00", "12:00", "14:00", "16:00"}},
	`^(UTC|[A-Z][A-Za-z]*(/[A-Za-z0-9_+-]+){1,2})$`: {good: []string{"UTC", "Europe/Berlin", "America/Argentina/Buenos_Aires", "Etc/GMT+8"}, bad: []string{"", "Local", "EST", "+08:00", "asia/shanghai", "../etc/passwd", "Asia/", "UTC\n"}},
	uuidPattern: {bad: []string{"", "not-a-uuid", "0a1b2c3d-0000-4000-8000-00000000000", "0a1b2c3d-0000-4000-8000-000000000001\n"}}, // the good one is the base's: it must exist
}

const uuidPattern = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

var formats = map[string]struct{ good, bad []string }{"date-time": {[]string{"2026-12-22T10:00:00Z", "2026-12-22T10:00:00.5+08:00"}, []string{"", "tomorrow", "2026-12-22", "2026-12-22 10:00:00"}}}

// ---- the contract ----

type published struct {
	t   *testing.T
	raw map[string]any
	id  string
	c   *jsonschema.Compiler
}

func theContract(t *testing.T) *published {
	t.Helper()
	b, err := os.ReadFile("../../api/contracts/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	p := &published{t: t, raw: doc.(map[string]any), c: jsonschema.NewCompiler()}
	p.id = p.raw["$id"].(string)
	p.c.AssertFormat()
	if err := p.c.AddResource(p.id, doc); err != nil {
		t.Fatal(err)
	}
	return p
}

// takes says whether the part of the contract at a pointer takes a value.
func (p *published) takes(pointer string, value any) bool {
	p.t.Helper()
	s, err := p.c.Compile(p.id + pointer)
	if err != nil {
		p.t.Fatalf("%s: %v", pointer, err)
	}
	b, _ := json.Marshal(value)
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		p.t.Fatal(err)
	}
	return s.Validate(v) == nil
}

// node is the schema at a pointer, a $ref followed, with the pointer of what it leads to.
func (p *published) node(pointer string) (map[string]any, string) {
	p.t.Helper()
	at := func(ptr string) map[string]any {
		var cur any = p.raw
		for _, k := range strings.Split(strings.TrimPrefix(ptr, "#/"), "/") {
			m, _ := cur.(map[string]any)
			cur = m[k]
		}
		m, ok := cur.(map[string]any)
		if !ok {
			p.t.Fatalf("the contract has nothing at %s", ptr)
		}
		return m
	}
	n := at(pointer)
	if ref, ok := n["$ref"].(string); ok {
		return at(ref), ref
	}
	return n, pointer
}

// limits are the words of a schema that limit a value, and what is no limit of its own: how a document is put together (required, the closed object)
// is the implementation's to say for a body (D91); the rule of a target's kinds is TestContractRejectsWhatTheWorkspaceRejects, and that a rule has either days or
// a day of the month is TestContractAndGoAgreeOnARule.
var (
	limits    = []string{"maxLength", "minLength", "maxItems", "minItems", "uniqueItems", "pattern", "enum", "const", "format", "maxProperties", "propertyNames", "minimum", "maximum"}
	notLimits = []string{"title", "description", "x-idp-telos-owner", "type", "required", "properties", "items", "additionalProperties", "allOf", "oneOf", "$ref"}
)

// declared lists every limit under a pointer ("pointer: word"), whatever a base has.
func (p *published) declared(pointer string, out map[string]bool) {
	n, pointer := p.node(pointer)
	for k := range n {
		switch {
		case slices.Contains(limits, k):
			out[pointer+": "+k] = true
		case !slices.Contains(notLimits, k):
			p.t.Errorf("%s: the contract limits with %q, which this test does not know", pointer, k)
		}
	}
	props, _ := n["properties"].(map[string]any)
	for k := range props {
		p.declared(pointer+"/properties/"+k, out)
	}
	for _, k := range []string{"items", "additionalProperties"} {
		if _, ok := n[k].(map[string]any); ok {
			p.declared(pointer+"/"+k, out)
		}
	}
}

// ---- the cases ----

type limitCase struct {
	pointer, word, what string // what: which side of the limit
	value               any
	free                bool // the contract is not asked: a NUL, which it does not speak of and no column takes
}

func number(v any) int { n, _ := strconv.Atoi(fmt.Sprint(v)); return n }

// several gives n different elements after the model of one.
func several(model any, n int, values []any) ([]any, error) {
	out := make([]any, 0, n)
	for i := range n {
		switch m := model.(type) {
		case map[string]any:
			c := clone(m).(map[string]any)
			for _, k := range []string{"name", "id"} {
				if _, ok := c[k]; ok {
					c[k] = fmt.Sprintf("n%d", i)
				}
			}
			out = append(out, c)
		case string:
			if values == nil {
				out = append(out, fmt.Sprintf("n%d", i))
				continue
			}
			if i >= len(values) {
				return nil, errors.New("there are not as many values as the list may hold")
			}
			out = append(out, values[i])
		default:
			return nil, fmt.Errorf("no way to make %d of %v", n, model)
		}
	}
	return out, nil
}

func clone(v any) any {
	b, _ := json.Marshal(v)
	var out any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	_ = dec.Decode(&out)
	return out
}

// casesOf are the values that try the limits of the schema at a pointer, made from the one the base has there.
func (p *published) casesOf(n map[string]any, pointer string, have any) (out []limitCase) {
	add := func(word, what string, v any) {
		out = append(out, limitCase{pointer: pointer, word: word, what: what, value: v})
	}
	pattern, _ := n["pattern"].(string)
	samples, known := patterns[pattern]
	if pattern != "" && !known {
		p.t.Errorf("%s: no examples for the pattern %s", pointer, pattern)
		return nil
	}
	text := func(size int) string {
		if pattern != "" && samples.grow != nil {
			return samples.grow(size)
		}
		return strings.Repeat("单", size)
	}
	if v, ok := n["maxLength"]; ok {
		add("maxLength", "at", text(number(v)))
		add("maxLength", "over", text(number(v)+1))
	}
	if v, ok := n["minLength"]; ok {
		add("minLength", "at", text(number(v)))
		add("minLength", "", strings.Repeat("单", number(v)-1))
	}
	if v, ok := n["maxItems"]; ok {
		items, _ := p.node(pointer + "/items")
		values, _ := items["enum"].([]any)
		if of, _ := items["pattern"].(string); patterns[of].many != nil {
			values = patterns[of].many
		}
		list, _ := have.([]any)
		if len(list) == 0 {
			p.t.Errorf("%s: the base has no element to make more of", pointer)
			return nil
		}
		for what, size := range map[string]int{"at": number(v), "over": number(v) + 1} {
			many, err := several(list[0], size, values)
			if err != nil {
				p.t.Errorf("%s: maxItems, %s: %v", pointer, what, err)
				continue
			}
			add("maxItems", what, many)
		}
	}
	if v, ok := n["minItems"]; ok { // null is an empty list here too, and an empty one is refused
		list, _ := have.([]any)
		add("minItems", "", list[:number(v)-1])
		add("minItems", "", nil)
	}
	if n["uniqueItems"] == true {
		list, _ := have.([]any)
		add("uniqueItems", "twice", append(slices.Clone(list), list[0]))
	}
	for i, s := range samples.good {
		add("pattern", fmt.Sprintf("good %d", i), s)
	}
	for i, s := range samples.bad {
		if s == "" {
			add("empty", "", "")
			continue
		}
		add("pattern", fmt.Sprintf("bad %d %.20q", i, s), s)
	}
	if pattern == uuidPattern {
		add("pattern", "the base's", have)
		out = append(out, limitCase{pointer: pointer, word: "upper case", value: strings.ToUpper(have.(string))})
	}
	if values, ok := n["enum"].([]any); ok {
		if pointer == "#/$defs/Target/properties/kind" { // a kind has its own fields: each is the base of a manifest
			values = []any{have}
		}
		for _, v := range values {
			add("enum", fmt.Sprint(v), v)
		}
		add("enum", "another", "nonsense")
		add("empty", "", "")
	}
	if v, ok := n["const"]; ok {
		add("const", "it", v)
		add("const", "another", "nonsense")
	}
	if f, ok := n["format"].(string); ok {
		s, known := formats[f]
		if !known {
			p.t.Errorf("%s: no examples for the format %s", pointer, f)
		}
		for i, v := range s.good {
			add("format", fmt.Sprintf("good %d", i), v)
		}
		for i, v := range s.bad {
			add("format", fmt.Sprintf("bad %d", i), v)
		}
	}
	for word, step := range map[string]int64{"maximum": 1, "minimum": -1} {
		if v, ok := n[word]; ok {
			m, _ := strconv.ParseInt(fmt.Sprint(v), 10, 64)
			add(word, "at", m)
			add(word, "over", m+step)
		}
	}
	if v, ok := n["maxProperties"]; ok {
		for what, size := range map[string]int{"at": number(v), "over": number(v) + 1} {
			m := map[string]any{}
			for i := range size {
				m[fmt.Sprintf("/p%d", i)] = nil
			}
			add("maxProperties", what, m)
		}
	}
	if names, ok := n["propertyNames"].(map[string]any); ok {
		s, known := patterns[fmt.Sprint(names["pattern"])]
		if !known || len(names) != 1 {
			p.t.Errorf("%s: the names of the properties are limited by %v, which this test does not know", pointer, names)
		}
		for i, k := range s.good {
			add("propertyNames", fmt.Sprintf("good %d", i), map[string]any{k: 1})
		}
		for i, k := range s.bad {
			add("propertyNames", fmt.Sprintf("bad %d", i), map[string]any{k: 1})
		}
	}
	switch {
	case n["type"] == "array" && n["minItems"] == nil:
		out = append(out, limitCase{pointer: "a list", word: "null", value: nil})
	case n["type"] == "object" && n["additionalProperties"] == nil: // kept as it is given: nothing else says that it is an object
		add("type", "null", nil)
		add("type", "a list", []any{})
		add("type", "a text", "x")
	case n["type"] == "string" && pattern == "" && n["format"] == nil && n["enum"] == nil:
		out = append(out, limitCase{pointer: pointer, word: "NUL", value: "a\x00b", free: true})
	}
	return out
}

// place puts a value into a copy of a body.
func place(body map[string]any, path []any, v any) map[string]any {
	out := clone(body).(map[string]any)
	var cur any = out
	for i, k := range path {
		switch c := cur.(type) {
		case map[string]any:
			if i == len(path)-1 {
				c[k.(string)] = v
			}
			cur = c[k.(string)]
		case []any:
			if i == len(path)-1 {
				c[k.(int)] = v
			}
			cur = c[k.(int)]
		}
	}
	return out
}

// walk calls each with every part of a base the contract describes.
func (p *published) walk(pointer string, have any, path []any, each func(n map[string]any, pointer string, have any, path []any)) {
	n, pointer := p.node(pointer)
	each(n, pointer, have, path)
	switch v := have.(type) {
	case map[string]any:
		props, _ := n["properties"].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(props)) {
			if x, ok := v[k]; ok {
				p.walk(pointer+"/properties/"+k, x, append(slices.Clone(path), k), each)
			}
		}
		if _, ok := n["additionalProperties"].(map[string]any); ok {
			for k, x := range v {
				p.walk(pointer+"/additionalProperties", x, append(slices.Clone(path), k), each)
			}
		}
	case []any:
		if len(v) > 0 {
			p.walk(pointer+"/items", v[0], append(slices.Clone(path), 0), each)
		}
	}
}

func TestWhatTheContractLimitsIsRefusedAtTheWrite(t *testing.T) {
	p := theContract(t)
	h, _, run := newSurface(t)
	h.withSchedules()
	defs := p.raw["$defs"].(map[string]any)
	reached, tried, differed := map[string]bool{}, map[string]bool{}, map[string]bool{}

	for _, w := range contractWrites(t, h, run) {
		t.Run(w.route, func(t *testing.T) {
			// every property is the caller's or the server's
			props := defs[w.def].(map[string]any)["properties"].(map[string]any)
			if got, want := slices.Sorted(maps.Keys(props)), slices.Sorted(slices.Values(append(slices.Clone(w.fields), w.filled...))); !slices.Equal(got, want) {
				t.Errorf("%s has %v, the table says %v", w.def, got, want)
			}
			declared := map[string]bool{}
			for _, f := range w.fields {
				if props[f] != nil {
					p.declared("#/$defs/"+w.def+"/properties/"+f, declared)
				}
			}
			for _, base := range w.bases {
				ask := func(name string, body map[string]any, ok bool) {
					t.Helper()
					st, out := w.send(body)
					switch said := fmt.Sprint(out); {
					case ok && st != 200 && st != 201:
						t.Errorf("%s: the contract takes it, the server answers %d %.200s", name, st, said)
					case ok && w.answer != "" && !p.takes("#/$defs/"+w.answer, out):
						t.Errorf("%s: what is answered does not follow the contract: %.300s", name, said)
					case !ok && st != 422 && st != 400 && !(w.unknown && st == 404):
						t.Errorf("%s: it must be refused with 422 (400 when it cannot be read), the server answers %d %.200s", name, st, said)
					}
				}
				ask("the base", base(), true)
				for _, f := range w.fields {
					have, ok := base()[f]
					if !ok {
						continue
					}
					p.walk("#/$defs/"+w.def+"/properties/"+f, have, []any{f}, func(n map[string]any, pointer string, have any, path []any) {
						for _, c := range p.casesOf(n, pointer, have) {
							tried[c.pointer+": "+c.word] = true
							takes := !c.free && p.takes(pointer, c.value)
							if at := strings.HasPrefix(c.what, "good") || c.what == "at"; !c.free && c.what != "" && (at || strings.HasPrefix(c.what, "bad") || c.what == "over") && takes != at {
								t.Fatalf("%s: %s, %s: the test's own value is wrong for the contract: %.80v", pointer, c.word, c.what, c.value)
							}
							key := c.pointer + ": " + c.word
							for _, k := range []string{key, w.route + ": " + key} {
								if _, on := differences[k]; on && !takes {
									differed[k], takes = true, true
								}
							}
							ask(fmt.Sprintf("%v: %s %s", path, c.word, c.what), place(base(), path, c.value), takes)
						}
					})
				}
			}
			for _, l := range slices.Sorted(maps.Keys(declared)) {
				reached[strings.Split(l, "/")[2]] = true
				if !tried[l] {
					t.Errorf("%s: the contract has a limit that no case tries", l)
				}
			}
			reached[w.def] = true
		})
	}
	for def := range defs {
		if _, no := notWritten[def]; reached[def] == no {
			t.Errorf("%s: a definition is either written through a route of the table or named in notWritten (reached: %v)", def, reached[def])
		}
	}
	for k := range differences {
		if !differed[k] {
			t.Errorf("%s: the table of differences names a case that does not come up", k)
		}
	}
	// the kinds of a target are the bases of the manifests
	kinds := defs["Target"].(map[string]any)["properties"].(map[string]any)["kind"].(map[string]any)["enum"].([]any)
	if len(kinds) != len(targets) {
		t.Errorf("the contract has the targets %v, the test has %d manifests", kinds, len(targets))
	}
	for _, k := range kinds {
		if !slices.ContainsFunc(targets, func(x map[string]any) bool { return x["kind"] == k }) {
			t.Errorf("no manifest has a target of the kind %v", k)
		}
	}
}

var targets = []map[string]any{
	{"kind": "host.run", "agent": "order-assistant"}, {"kind": "eer.decision", "decision": "approve"}, {"kind": "webhook", "url": "https://orders.example/hook"},
}

// contractWrites are the routes. A body that is accepted leaves something behind, so what names it is new in every base.
func contractWrites(t *testing.T, h *h6, run string) []write {
	serial := 0
	next := func() string { serial++; return fmt.Sprintf("s%d", serial) }
	const ws = "/v1/workspaces/us-ops"
	object := map[string]any{"type": "object"}
	manifest := func(target map[string]any) func() map[string]any {
		return func() map[string]any { // a new name and a new version, so that a case may set either
			return map[string]any{"schemaVersion": "idp.workspace.app/v1", "name": next(), "version": fmt.Sprintf("1.0.%d", serial), "title": "T", "description": "D", "publisher": "P",
				"entry": map[string]any{"url": "https://orders.example/"}, "capabilities": []any{"context.read"}, "config": map[string]any{"schema": object},
				"actions": []any{map[string]any{"name": "act", "title": "T", "description": "D", "input": object, "target": target, "roles": []any{"approver"}, "confirm": true}}}
		}
	}
	item := func() map[string]any {
		return map[string]any{"externalRef": next(), "kind": "task", "title": "T", "summary": "S", "priority": "normal", "dueAt": "2026-12-22T10:00:00Z",
			"ref":       map[string]any{"system": "external", "kind": "order", "id": "1", "url": "https://erp.example/1"},
			"assignees": map[string]any{"subjects": []any{"bob"}, "roles": []any{"approver"}},
			"actions":   []any{map[string]any{"app": "orders", "action": "order.hold", "label": "L", "input": map[string]any{"orderId": "1"}}},
			"entities":  []any{map[string]any{"type": "order", "id": "1"}}}
	}
	post := func(path, who string) func(map[string]any) (int, map[string]any) {
		return func(body map[string]any) (int, map[string]any) { return h.call("POST", path, who, body) }
	}
	closing := func(status string) func(map[string]any) (int, map[string]any) {
		return func(body map[string]any) (int, map[string]any) {
			it := item()
			h.must(201, "POST", ws+"/inbox/items", "svc-eer", it)
			body["externalRef"], body["status"] = it["externalRef"], status // which item, and how: not part of the resolution
			return h.call("POST", ws+"/inbox/close", "svc-eer", body)
		}
	}
	seen := h.must(201, "POST", ws+"/inbox/items", "svc-eer", item())["itemId"]
	var manifests []func() map[string]any
	for _, x := range targets {
		manifests = append(manifests, manifest(x))
	}
	resolution := []func() map[string]any{func() map[string]any { return map[string]any{"outcome": "done", "note": "N"} }}
	rules := []func() map[string]any{
		func() map[string]any {
			return map[string]any{"days": []any{1, 5}, "at": []any{"09:00", "12:00"}, "tz": "Asia/Shanghai"}
		},
		func() map[string]any { return map[string]any{"monthDay": 3, "at": []any{"09:00"}, "tz": "UTC"} },
	}
	var plans, changes []func() map[string]any
	for _, rule := range rules {
		plans = append(plans, func() map[string]any {
			return map[string]any{"app": "desk", "action": "ask", "name": "N", "input": map[string]any{"message": "x"}, "rule": rule()}
		})
		changes = append(changes, func() map[string]any {
			return map[string]any{"name": "N", "input": map[string]any{"message": "x"}, "rule": rule(), "status": "paused"}
		})
	}
	gone := func(st int, out map[string]any) (int, map[string]any) { // a member keeps few of them
		if id, ok := out["scheduleId"].(string); ok {
			h.must(204, "DELETE", ws+"/schedules/"+id, "bob", nil)
		}
		return st, out
	}
	filled := []string{"scheduleId", "workspaceId", "app", "action", "pausedCode", "nextDue", "failures", "version", "createdAt", "updatedAt", "last"} // app and action name what is installed
	return []write{
		{route: "POST schedules", def: "Schedule", fields: []string{"name", "input", "rule"}, filled: append([]string{"status"}, filled...), answer: "Schedule", bases: plans,
			send: func(body map[string]any) (int, map[string]any) {
				return gone(h.call("POST", ws+"/schedules", "bob", body))
			}},
		{route: "PATCH schedules", def: "Schedule", fields: []string{"name", "input", "rule", "status"}, filled: filled, answer: "Schedule", bases: changes,
			send: func(body map[string]any) (int, map[string]any) {
				id := h.must(201, "POST", ws+"/schedules", "bob", plans[0]())["scheduleId"].(string)
				st, out := h.call("PATCH", ws+"/schedules/"+id, "bob", body)
				_, _ = gone(st, map[string]any{"scheduleId": id})
				return st, out
			}},
		{route: "POST workspaces", def: "Workspace", fields: []string{"name", "displayName"}, filled: []string{"workspaceId", "createdBy", "createdAt", "archivedAt"}, answer: "Workspace",
			bases: []func() map[string]any{func() map[string]any { return map[string]any{"name": next(), "displayName": "D"} }}, send: post("/api/v1/workspaces", "alice")},
		{route: "POST apps", def: "AppManifest", answer: "AppRelease", bases: manifests, send: post("/api/v1/apps", "alice"),
			fields: []string{"schemaVersion", "name", "version", "title", "description", "publisher", "entry", "capabilities", "actions", "config"}},
		{route: "POST apps/revoke", def: "Revocation", fields: []string{"reason"}, filled: []string{"by", "at"}, answer: "AppRelease",
			bases: []func() map[string]any{func() map[string]any { return map[string]any{"reason": "R"} }},
			send: func(body map[string]any) (int, map[string]any) {
				m := manifests[0]()
				h.must(201, "POST", "/api/v1/apps", "alice", m)
				return h.call("POST", fmt.Sprintf("/api/v1/apps/%v/%v/revoke", m["name"], m["version"]), "alice", body)
			}},
		{route: "POST inbox/items", def: "InboxItem", answer: "InboxItem", bases: []func() map[string]any{item}, send: post(ws+"/inbox/items", "svc-eer"),
			fields: []string{"externalRef", "kind", "title", "summary", "ref", "assignees", "priority", "dueAt", "actions", "entities"},
			filled: []string{"itemId", "workspaceId", "producer", "status", "resolution", "sources", "unverifiedCitations", "knowledgeSources", "unlistedCitations", "version", "createdAt", "updatedAt", "readAt", "archivedAt"}},
		{route: "POST inbox/close, resolved", def: "Resolution", fields: []string{"outcome", "note"}, filled: []string{"by", "at"}, answer: "InboxItem", bases: resolution, send: closing("resolved")},
		{route: "POST inbox/close, withdrawn", def: "Resolution", fields: []string{"outcome", "note"}, filled: []string{"by", "at"}, answer: "InboxItem", bases: resolution, send: closing("withdrawn")},
		{route: "PUT context", def: "WorkContext", fields: []string{"entities", "app", "thread", "itemId"}, filled: []string{"workspaceId", "subject", "version", "updatedAt"}, answer: "WorkContext", unknown: true,
			bases: []func() map[string]any{func() map[string]any {
				return map[string]any{"entities": []any{map[string]any{"type": "order", "id": "1"}}, "app": "orders", "thread": "T", "itemId": seen}
			}},
			send: func(body map[string]any) (int, map[string]any) { return h.call("PUT", ws+"/context", "bob", body) }},
		{route: "POST surface/refresh", def: "SurfaceRefresh", fields: []string{"set"}, bases: []func() map[string]any{func() map[string]any { return map[string]any{"set": map[string]any{"/a": 1}} }},
			send: post(ws+"/runs/"+run+"/surface/refresh", "bob")},
		{route: "POST tool-calls/answer", def: "QuestionAnswer", fields: []string{"answers", "reply", "skip"}, send: post(ws+"/runs/"+run+"/tool-calls/call_1/answer", "bob"),
			bases: []func() map[string]any{
				func() map[string]any {
					return map[string]any{"answers": []any{map[string]any{"selected": []any{0}, "text": "T"}}}
				},
				func() map[string]any { return map[string]any{"reply": "R"} }, func() map[string]any { return map[string]any{"skip": true} },
			}},
	}
}

// ---- what the walk does not say ----

// The three differences, and what is stored for each.
func TestWhereTheServerDiffersFromTheContractOnPurpose(t *testing.T) {
	h := newH6(t)
	h.setup()
	const ws = "/v1/workspaces/us-ops"
	it := h.must(201, "POST", ws+"/inbox/items", "svc-eer", map[string]any{"externalRef": "a", "kind": "task", "title": "T", "ref": map[string]any{"system": "external", "kind": "x", "id": "1"}})
	id := it["itemId"].(string)
	if got := h.must(200, "PUT", ws+"/context", "bob", map[string]any{"entities": []any{}, "itemId": strings.ToUpper(id)}); got["itemId"] != id {
		t.Errorf("an item id in upper case is stored as %v", got["itemId"])
	}
	for name, lists := range map[string]string{"missing": "", "null": `, "capabilities": null, "actions": null`} {
		out := h.must(201, "POST", "/api/v1/apps", "alice", `{"schemaVersion": "idp.workspace.app/v1", "name": "lists-`+name+`", "version": "1.0.0", "title": "T", "publisher": "P"`+lists+`}`)
		if m, _ := json.Marshal(out["manifest"]); !strings.Contains(string(m), `"actions":[]`) || !strings.Contains(string(m), `"capabilities":[]`) {
			t.Errorf("%s: %s", name, m)
		}
	}
}

// idp-eer's own bodies, as its runtime/internal/workspaceinbox/client.go marshals them: a withdrawal has an empty outcome, and its projector stops and
// asks again for ever when a close is refused with anything but 404 and 409.
func TestIdpEersOwnBodiesAreTaken(t *testing.T) {
	h := newH6(t)
	h.setup()
	const ws = "/v1/workspaces/us-ops/inbox/"
	put := func(n string) {
		h.must(201, "POST", ws+"items", "svc-eer", `{"actions":[{"action":"approval.approve","app":"orders","label":"Approve"},{"action":"approval.reject","app":"orders","label":"Reject"}],"assignees":{"roles":["approver"],"subjects":[]},"externalRef":"execution:`+n+`/approval","kind":"approval","priority":"high","ref":{"id":"execution:`+n+`","kind":"execution","system":"eer","url":"https://eer.example/executions/execution:`+n+`"},"summary":"The execution waits for a T2 human approval. Approving lets EER dispatch it; rejecting ends it. EER records the decision.","title":"Approval needed: execution:`+n+`"}`)
	}
	for n, c := range map[string]struct{ body, status, outcome string }{
		"7f3a": {`{"externalRef":"execution:7f3a/approval","note":"EER: the execution left the approval wait (cancel_requested)","outcome":"","status":"withdrawn"}`, "withdrawn", "withdrawn"},
		"7f3b": {`{"externalRef":"execution:7f3b/approval","note":"EER: rejected (approval_rejected)","outcome":"rejected","status":"resolved"}`, "resolved", "rejected"},
	} {
		put(n)
		out := h.must(200, "POST", ws+"close", "svc-eer", c.body)
		if res := out["resolution"].(map[string]any); out["status"] != c.status || res["outcome"] != c.outcome {
			t.Errorf("%s: %v %v", n, out["status"], res)
		}
		if !theContract(t).takes("#/$defs/InboxItem", out) {
			t.Errorf("%s: the closed item does not follow the contract: %v", n, out)
		}
	}
	put("7f3c")
	if st, out := h.call("POST", ws+"close", "svc-eer", `{"externalRef":"execution:7f3c/approval","outcome":"","status":"resolved"}`); st != 422 {
		t.Errorf("a resolution without an outcome: %d %v", st, out)
	}
}

// PostgreSQL takes no NUL, in a text or in a jsonb: what carries one is refused before it, also deep in a document that is kept as it was given.
// The texts that are fields of the contract are tried by TestWhatTheContractLimitsIsRefusedAtTheWrite.
func TestANulInAStoredTextIsRefused(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.withSchedules()
	const ws, nul = "/v1/workspaces/us-ops", `\u0000`
	item := func(input string) string {
		return `{"externalRef":"x","kind":"task","title":"T","ref":{"system":"external","kind":"x","id":"1"},"actions":[{"app":"orders","action":"order.hold","input":` + input + `}]}`
	}
	app := func(name, input, config string) string {
		return `{"schemaVersion":"idp.workspace.app/v1","name":"` + name + `","version":"1.0.0","title":"T","publisher":"P","actions":[{"name":"a","title":"T","schedulable":true,"target":{"kind":"host.run","agent":"a"},"input":` + input + `}],"config":{"schema":` + config + `}}`
	}
	h.must(201, "POST", "/api/v1/apps", "alice", app("free", `{"type":"object"}`, `{"type":"object"}`))
	h.must(201, "POST", "/api/v1/apps", "alice", app("plan", `{"type":"object"}`, `{"type":"object"}`))
	h.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/plan", "alice", `{"version":"1.0.0","config":{}}`)
	for name, c := range map[string]struct{ method, path, who, body string }{
		"a value of a preset input": {"POST", ws + "/inbox/items", "svc-eer", item(`{"a":["b` + nul + `"]}`)},
		"a key of a preset input":   {"POST", ws + "/inbox/items", "svc-eer", item(`{"a":{"b` + nul + `":1}}`)},
		"the schema of an input":    {"POST", "/api/v1/apps", "alice", app("n1", `{"type":"object","description":"`+nul+`"}`, `{"type":"object"}`)},
		"the schema of a config":    {"POST", "/api/v1/apps", "alice", app("n2", `{"type":"object"}`, `{"type":"object","title":"`+nul+`"}`)},
		"a configuration":           {"PUT", "/api/v1/workspaces/us-ops/installations/free", "alice", `{"version":"1.0.0","config":{"a":"` + nul + `"}}`},
		"a schedule's input":        {"POST", ws + "/schedules", "bob", `{"app":"plan","action":"a","name":"N","input":{"a":["b` + nul + `"]},"rule":{"monthDay":1,"at":["09:00"],"tz":"UTC"}}`},
		"a key of that":             {"POST", ws + "/schedules", "bob", `{"app":"plan","action":"a","name":"N","input":{"b` + nul + `":1},"rule":{"monthDay":1,"at":["09:00"],"tz":"UTC"}}`},
		"a schedule's name":         {"POST", ws + "/schedules", "bob", `{"app":"plan","action":"a","name":"N` + nul + `","input":{},"rule":{"monthDay":1,"at":["09:00"],"tz":"UTC"}}`},
		"a member who is held":      {"PUT", "/v1/admin/schedules/members/a%00b", "alice", `{"held":true}`},
		"a member":                  {"PUT", "/api/v1/workspaces/us-ops/members/a%00b", "alice", `{"roles":[]}`},
		"which item is closed":      {"POST", ws + "/inbox/close", "svc-eer", `{"externalRef":"` + nul + `","status":"withdrawn"}`},
	} {
		if st, out := h.call(c.method, c.path, c.who, c.body); st != 422 {
			t.Errorf("%s: %d %v", name, st, out)
		}
	}
	// a backslash before u0000 is six characters, not a NUL; half of a surrogate pair is none either, and jsonb takes neither as it stands
	for i, text := range []string{`\\u0000`, `\ud800`} {
		h.must(map[bool]int{true: 201, false: 200}[i == 0], "POST", ws+"/inbox/items", "svc-eer", item(`{"a":"`+text+`"}`))
	}
	h.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/free", "alice", `{"version":"1.0.0","config":{"a":"\\u0000 \ud800"}}`)
}

// The message of a recorded failure is at most what the contract says a Problem holds, whoever's text is in it.
func TestTheMessageOfARecordedFailureIsBounded(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{"approver"}})
	const ws = "/v1/workspaces/us-ops"
	it := h.must(201, "POST", ws+"/inbox/items", "svc-eer", map[string]any{"externalRef": "e", "kind": "approval", "title": "T", "ref": map[string]any{"system": "eer", "kind": "execution", "id": "execution:1"},
		"actions": []any{map[string]any{"app": "orders", "action": "approval.approve"}}})
	for name, id := range map[string]string{"long": strings.Repeat("单", 5000), "with a NUL": "a\x00b"} {
		st, out := h.call("POST", ws+"/actions/invoke", "bob", map[string]any{"app": "orders", "action": "approval.approve", "itemId": it["itemId"], "input": map[string]any{"executionId": id}})
		if st != 422 || code(out) != "INVALID_INPUT" {
			t.Fatalf("%s: %d %.300s", name, st, fmt.Sprint(out))
		}
		message := out["error"].(map[string]any)["message"].(string)
		if !strings.HasPrefix(message, "executionId ") || !theContract(t).takes("#/$defs/Invocation", out["invocation"]) {
			t.Errorf("%s: %d characters: %.80s", name, len([]rune(message)), message)
		}
	}
}

// The app's backend has acted when its answer is recorded: whatever a text of it holds, the invocation succeeded and the caller is told so (D92). What
// jsonb does not take is replaced; the rest of the answer, the numbers too, is as it was given.
func TestAnAnswerWithANulIsRecordedAndTheActionSucceeded(t *testing.T) {
	h := newH6(t)
	h.setup()
	const invoke = "/v1/workspaces/us-ops/actions/invoke"
	answer := `{"ticket":"T\u0000-7","k\u0000":["\ud800","\\u0000"],"n":12345678901234567890.10,"raw":"` + "\xff" + `"}`
	h.hook.replies = func(recorded) (int, string) { return 200, answer }
	ask := map[string]any{"app": "orders", "action": "order.hold", "input": map[string]any{"orderId": "1", "reason": "r"}}
	first := h.must(201, "POST", invoke, "bob", ask, "Idempotency-Key", "nul-1")
	again := h.must(200, "POST", invoke, "bob", ask, "Idempotency-Key", "nul-1")
	for name, out := range map[string]map[string]any{"the answer": first, "its replay": again} {
		body := out["result"].(map[string]any)["body"].(map[string]any)
		if out["status"] != "succeeded" || body["ticket"] != "T\ufffd-7" || fmt.Sprintf("%q", body["k\ufffd"]) != `["`+"\ufffd"+`" "\\u0000"]` || body["raw"] != "\ufffd" {
			t.Errorf("%s: %q", name, out)
		}
	}
	if got := h.count(`SELECT count(*) FROM action_invocations WHERE result->'body'->>'n' = '12345678901234567890.10'`); got != 1 || h.hook.count() != 1 {
		t.Errorf("%d records with the number as it was given, %d calls of the backend", got, h.hook.count())
	}
}

// What is only compared with stored texts is refused like a text that would be stored, not with PostgreSQL's words as a 500 (D92).
func TestANulInWhatIsOnlyLookedUpIsRefused(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.withSchedules()
	h.openEraser()
	for _, c := range []struct{ method, path, who, body string }{
		{"GET", "/v1/workspaces/us%00ops", "bob", ""},
		{"GET", "/api/v1/apps/orders/1%002", "alice", ""},
		{"GET", "/api/v1/apps?name=%00", "alice", ""},
		{"GET", "/api/v1/workspaces/us-ops/invocations?subject=a%ffb", "alice", ""},
		{"GET", "/v1/workspaces/us-ops/inbox?kind=%00", "bob", ""},
		{"GET", "/v1/workspaces/us-ops/files?source=%00", "bob", ""},
		{"DELETE", "/api/v1/workspaces/us-ops/members/%00", "alice", ""},
		{"GET", "/v1/workspaces/us-ops/conversations/%00/deletion", "bob", ""},
		{"PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", `{"version":"1\u0000"}`},
		{"GET", "/v1/workspaces/us%00ops/schedules", "bob", ""},
	} {
		st, out := h.call(c.method, c.path, c.who, c.body)
		if st != 422 || code(out) != "INVALID" {
			t.Errorf("%s %s: %d %v", c.method, c.path, st, out)
		}
	}
	// a file's name is cleaned, not compared: it still loses the character and is taken
	if out := h.must(201, "POST", "/v1/workspaces/us-ops/files?name=a%00b.txt", "bob", "text"); out["name"] != "ab.txt" {
		t.Errorf("%v", out)
	}
}
