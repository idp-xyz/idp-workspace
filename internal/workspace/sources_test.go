package workspace_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"idp-workspace/internal/workspace"
)

const goodHash = "5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"

func parse(t *testing.T, raw string) ([]workspace.RunSource, []int, int) {
	t.Helper()
	return workspace.ParseRunSources(json.RawMessage(raw))
}

func TestAValidSourceIsKeptAndTheListIsOrderedByNumber(t *testing.T) {
	got, unverified, dropped := parse(t, `{"sources":[
		{"n":4,"title":"Four","url":"HTTP://b.example/x?q=1#f","cited":true},
		{"n":2,"title":"Two","url":"https://a.example/","fetchedAt":"2026-11-19T10:00:00+08:00","sha256":"`+goodHash+`","cited":false,"excerpt":"never kept"}],
		"unverifiedCitations":[9,7,7],"droppedInvalid":0,"conflicts":0,"checked":true}`)
	if dropped != 0 || len(got) != 2 || got[0].N != 2 || got[1].N != 4 || !got[1].Cited || got[0].SHA256 != goodHash {
		t.Fatalf("%+v %d", got, dropped)
	}
	if got[0].FetchedAt == nil || got[0].FetchedAt.Location().String() != "UTC" || got[0].FetchedAt.Hour() != 2 {
		t.Fatalf("fetchedAt is kept in UTC: %v", got[0].FetchedAt)
	}
	if fmt.Sprint(unverified) != "[7 9]" {
		t.Fatalf("unverified numbers are unique and ascending: %v", unverified)
	}
	if d, _, _ := parse(t, `{"sources":[{"n":1,"title":"a\u202eb\n c","url":"https://a.example/","cited":false}]}`); len(d) != 1 || d[0].Title != "ab c" {
		t.Fatalf("the title is cleaned when it is read: %+v", d)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "excerpt") || strings.Contains(string(raw), "never kept") {
		t.Fatalf("a field of the contract's is kept, nothing else: %s", raw)
	}
}

func TestEachKindOfInvalidSourceIsDroppedAndTheOthersStay(t *testing.T) {
	bad := map[string]string{
		"n is zero":                `{"n":0,"title":"t","url":"https://a.example/","cited":false}`,
		"n is negative":            `{"n":-1,"title":"t","url":"https://a.example/","cited":false}`,
		"n is a fraction":          `{"n":1.5,"title":"t","url":"https://a.example/","cited":false}`,
		"n is a string":            `{"n":"3","title":"t","url":"https://a.example/","cited":false}`,
		"n is above the bound":     `{"n":1000001,"title":"t","url":"https://a.example/","cited":false}`,
		"n is missing":             `{"title":"t","url":"https://a.example/","cited":false}`,
		"title is a number":        `{"n":5,"title":7,"url":"https://a.example/","cited":false}`,
		"title is missing":         `{"n":5,"url":"https://a.example/","cited":false}`,
		"url is a javascript link": `{"n":5,"title":"t","url":"javascript:alert(1)","cited":false}`,
		"url is a data link":       `{"n":5,"title":"t","url":"data:text/html,<script>1</script>","cited":false}`,
		"url is ftp":               `{"n":5,"title":"t","url":"ftp://a.example/f","cited":false}`,
		"url has no scheme":        `{"n":5,"title":"t","url":"a.example/x","cited":false}`,
		"url has no host":          `{"n":5,"title":"t","url":"https:///x","cited":false}`,
		"url has user information": `{"n":5,"title":"t","url":"https://user:pw@a.example/","cited":false}`,
		"url has a space":          `{"n":5,"title":"t","url":"https://a.example/a b","cited":false}`,
		"url has a newline":        `{"n":5,"title":"t","url":"https://a.example/\n","cited":false}`,
		"url has a bidi override":  `{"n":5,"title":"t","url":"https://a.example/‮","cited":false}`,
		"url is too long":          `{"n":5,"title":"t","url":"https://a.example/` + strings.Repeat("a", 2048) + `","cited":false}`,
		"url is an object":         `{"n":5,"title":"t","url":{"x":1},"cited":false}`,
		"fetchedAt is no time":     `{"n":5,"title":"t","url":"https://a.example/","fetchedAt":"yesterday","cited":false}`,
		"sha256 is short":          `{"n":5,"title":"t","url":"https://a.example/","sha256":"abcd","cited":false}`,
		"sha256 is uppercase":      `{"n":5,"title":"t","url":"https://a.example/","sha256":"` + strings.ToUpper(goodHash) + `","cited":false}`,
		"cited is a string":        `{"n":5,"title":"t","url":"https://a.example/","cited":"yes"}`,
		"the entry is a string":    `"https://a.example/"`,
		"the entry is null":        `null`,
		"the entry is a list":      `[1,2]`,
	}
	for name, entry := range bad {
		got, _, dropped := parse(t, `{"sources":[{"n":1,"title":"kept","url":"https://ok.example/","cited":true},`+entry+`]}`)
		if len(got) != 1 || got[0].N != 1 || dropped != 1 {
			t.Errorf("%s: %+v dropped %d", name, got, dropped)
		}
	}
	// a number given twice keeps the first; null and empty optional fields mean "not given"
	got, _, dropped := parse(t, `{"sources":[{"n":3,"title":"first","url":"https://a.example/1","cited":true},{"n":3,"title":"second","url":"https://a.example/2","cited":false},
		{"n":4,"title":"","url":"https://a.example/4","fetchedAt":null,"sha256":"","cited":false}]}`)
	if len(got) != 2 || got[0].Title != "first" || got[1].FetchedAt != nil || got[1].SHA256 != "" || dropped != 1 {
		t.Fatalf("%+v %d", got, dropped)
	}
	for _, v := range []string{``, `null`, `[]`, `"x"`, `{"sources":"x"}`, `{"sources":{}}`, `{}`} {
		if s, u, _ := parse(t, v); s != nil || u != nil {
			t.Errorf("%q leaves nothing: %v %v", v, s, u)
		}
	}
}

func TestNoMoreThanAHundredSourcesAreKeptWhateverTheHostSends(t *testing.T) {
	var entries []string
	for n := 150; n >= 1; n-- { // out of order: the first hundred by number are the ones kept
		entries = append(entries, fmt.Sprintf(`{"n":%d,"title":"t%d","url":"https://a.example/%d","cited":false}`, n, n, n))
	}
	got, _, dropped := parse(t, `{"sources":[`+strings.Join(entries, ",")+`]}`)
	if len(got) != 100 || got[0].N != 1 || got[99].N != 100 || dropped != 50 {
		t.Fatalf("%d kept, first %d last %d, dropped %d", len(got), got[0].N, got[len(got)-1].N, dropped)
	}
	// the work on one event is bounded too
	entries = entries[:0]
	for n := 1; n <= 5000; n++ {
		entries = append(entries, `{"n":0}`)
	}
	if got, _, dropped := parse(t, `{"sources":[`+strings.Join(entries, ",")+`]}`); len(got) != 0 || dropped != 5000 {
		t.Fatalf("%d %d", len(got), dropped)
	}
}

func TestUnverifiedNumbersAreIntegersFromOneToNineHundredNinetyNineThousand(t *testing.T) {
	_, u, _ := parse(t, `{"unverifiedCitations":[5,0,-2,1000000,2.5,"7",null,999999,1,5]}`)
	if fmt.Sprint(u) != "[1 5 999999]" {
		t.Fatalf("%v", u)
	}
	var many []string
	for n := 1; n <= 300; n++ {
		many = append(many, fmt.Sprint(n))
	}
	if _, u, _ := parse(t, `{"unverifiedCitations":[`+strings.Join(many, ",")+`]}`); len(u) != 100 {
		t.Fatalf("at most 100 numbers: %d", len(u))
	}
}

func TestATitleIsCleanedOfControlAndBidiCharactersAndCut(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                       "plain",
		"  two   words \n and\ttabs ": "two words and tabs",
		"a\x00b\x07c\x1b[31m":         "abc[31m",
		"safe‮txt.exe":                "safetxt.exe",
		"x⁦y⁩z​w\ufeff":               "xyzw",
		"line break here":             "line break here",
		"bad \xff utf8":               "bad � utf8",
		"<script>alert(1)</script>":   "<script>alert(1)</script>", // markup is not removed: it is escaped where it is shown
		"":                            "",
		"\n\t ":                       "",
	} {
		if got := workspace.CleanSourceTitle(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	exactly := strings.Repeat("字", workspace.MaxSourceTitle)
	if got := workspace.CleanSourceTitle(exactly); got != exactly {
		t.Errorf("300 characters stay whole")
	}
	got := workspace.CleanSourceTitle(exactly + "字")
	if r := []rune(got); len(r) != workspace.MaxSourceTitle || r[len(r)-1] != '…' {
		t.Errorf("a longer title is cut to %d characters and ends with an ellipsis: %d %q", workspace.MaxSourceTitle, len(r), got[len(got)-6:])
	}
	if got := workspace.CleanSourceTitle(strings.Repeat("x ", 1<<20)); len([]rune(got)) != workspace.MaxSourceTitle {
		t.Errorf("a huge title is cut: %d", len(got))
	}
}

func TestTheStoreCheckRefusesWhatTheFollowerWouldNotKeep(t *testing.T) {
	ok := workspace.RunSource{N: 1, Title: "t", URL: "https://a.example/"}
	for name, s := range map[string]workspace.RunSource{
		"javascript":  {N: 1, Title: "t", URL: "javascript:alert(1)"},
		"dirty":       {N: 1, Title: "a‮b", URL: "https://a.example/"},
		"number zero": {N: 0, Title: "t", URL: "https://a.example/"},
	} {
		if workspace.ValidRunSources([]workspace.RunSource{s}, nil) == nil {
			t.Errorf("%s is stored", name)
		}
	}
	if workspace.ValidRunSources([]workspace.RunSource{ok, ok}, nil) == nil {
		t.Error("numbers must be unique")
	}
	if err := workspace.ValidRunSources([]workspace.RunSource{ok}, []int{2}); err != nil {
		t.Error(err)
	}
}

// --- idp.telos.host 1.13.0 (ADR-0001 D32): knowledge sources, webN and unlistedCitations ---

const host113 = `{"sources":[{"n":2,"title":"Carrier notices","url":"https://carrier.example/n","webN":1,"cited":true}],
	"knowledgeSources":[{"n":3,"title":"Returns policy","documentId":"doc_9","where":"Refunds > Limits","source":"policies","cited":true},
	                    {"n":1,"title":"Order handbook","documentId":"doc_1","cited":false}],
	"unverifiedCitations":[40],"unlistedCitations":[12,5,5]}`

func TestARunOf113WithAllThreeListsIsKeptWholeAndEachListIsOrdered(t *testing.T) {
	raw := json.RawMessage(host113)
	web, unverified, dropped := workspace.ParseRunSources(raw)
	know, kdropped := workspace.ParseKnowledgeSources(raw)
	unlisted := workspace.ParseUnlistedCitations(raw)
	if dropped != 0 || kdropped != 0 || len(web) != 1 || web[0].N != 2 || web[0].WebN != 1 {
		t.Fatalf("web: %+v %d", web, dropped)
	}
	if len(know) != 2 || know[0].N != 1 || know[1].N != 3 || know[1].DocumentID != "doc_9" || know[1].Where != "Refunds > Limits" || know[1].Source != "policies" || !know[1].Cited || know[0].Where != "" || know[0].Cited {
		t.Fatalf("knowledge: %+v", know)
	}
	if fmt.Sprint(unverified) != "[40]" || fmt.Sprint(unlisted) != "[5 12]" {
		t.Fatalf("unverified %v unlisted %v", unverified, unlisted)
	}
}

func TestARunOf112ShapeStillParsesAndHasNoKnowledgeOrUnlisted(t *testing.T) {
	raw := json.RawMessage(`{"sources":[{"n":1,"title":"t","url":"https://a.example/","cited":true}],"unverifiedCitations":[7]}`)
	web, unverified, dropped := workspace.ParseRunSources(raw)
	know, kd := workspace.ParseKnowledgeSources(raw)
	if len(web) != 1 || web[0].WebN != 0 || fmt.Sprint(unverified) != "[7]" || dropped != 0 || know != nil || kd != 0 || workspace.ParseUnlistedCitations(raw) != nil {
		t.Fatalf("%+v %v %d %v", web, unverified, dropped, know)
	}
	if b, _ := json.Marshal(web[0]); strings.Contains(string(b), "webN") {
		t.Fatalf("an absent webN stays absent: %s", b)
	}
}

func TestEachKindOfInvalidKnowledgeSourceIsDroppedAndTheOthersStay(t *testing.T) {
	bad := map[string]string{
		"n is zero":              `{"n":0,"title":"t","documentId":"d","cited":false}`,
		"n is above the bound":   `{"n":1000000,"title":"t","documentId":"d","cited":false}`,
		"n is a string":          `{"n":"3","title":"t","documentId":"d","cited":false}`,
		"title is missing":       `{"n":5,"documentId":"d","cited":false}`,
		"documentId is missing":  `{"n":5,"title":"t","cited":false}`,
		"documentId is empty":    `{"n":5,"title":"t","documentId":"","cited":false}`,
		"documentId is too long": `{"n":5,"title":"t","documentId":"` + strings.Repeat("d", 129) + `","cited":false}`,
		"documentId has a space": `{"n":5,"title":"t","documentId":"a b","cited":false}`,
		"documentId has a bidi":  `{"n":5,"title":"t","documentId":"a\u202eb","cited":false}`,
		"where is a number":      `{"n":5,"title":"t","documentId":"d","where":3,"cited":false}`,
		"source is a number":     `{"n":5,"title":"t","documentId":"d","source":3,"cited":false}`,
		"cited is not a boolean": `{"n":5,"title":"t","documentId":"d","cited":"yes"}`,
	}
	var entries []string
	for _, e := range bad {
		entries = append(entries, e)
	}
	entries = append(entries, `{"n":9,"title":"Good","documentId":"ok","cited":true}`)
	got, dropped := workspace.ParseKnowledgeSources(json.RawMessage(`{"knowledgeSources":[` + strings.Join(entries, ",") + `]}`))
	if len(got) != 1 || got[0].N != 9 || dropped != len(bad) {
		t.Fatalf("%+v dropped %d, want %d", got, dropped, len(bad))
	}
}

func TestKnowledgeTextIsCleanedAndCutAndANumberGivenTwiceKeepsTheFirst(t *testing.T) {
	long := strings.Repeat("w", 1500)
	got, _ := workspace.ParseKnowledgeSources(json.RawMessage(`{"knowledgeSources":[
		{"n":1,"title":"a\u202eb\n<script>","documentId":"d","where":"p.\u0000 3\t> x","source":"pol\u200bicies","cited":false},
		{"n":1,"title":"second","documentId":"e","cited":false},
		{"n":2,"title":"t","documentId":"d","where":"` + long + `","cited":false}]}`))
	if len(got) != 2 || got[0].Title != "ab <script>" || got[0].Where != "p. 3 > x" || got[0].Source != "policies" || got[0].DocumentID != "d" {
		t.Fatalf("%+v", got)
	}
	if n := len([]rune(got[1].Where)); n != workspace.MaxKnowledgeWhere || !strings.HasSuffix(got[1].Where, "…") {
		t.Fatalf("where is cut to %d characters: %d", workspace.MaxKnowledgeWhere, n)
	}
}

func TestNoMoreThanAHundredKnowledgeSourcesAndUnlistedNumbersAreKept(t *testing.T) {
	var ks, us []string
	for n := 1; n <= 150; n++ {
		ks = append(ks, fmt.Sprintf(`{"n":%d,"title":"t","documentId":"d%d","cited":false}`, n, n))
		us = append(us, fmt.Sprint(n))
	}
	raw := json.RawMessage(`{"knowledgeSources":[` + strings.Join(ks, ",") + `],"unlistedCitations":[0,-1,2.5,"3",null,` + strings.Join(us, ",") + `]}`)
	got, dropped := workspace.ParseKnowledgeSources(raw)
	if len(got) != workspace.MaxRunSources || dropped != 50 || got[99].N != 100 {
		t.Fatalf("%d kept, %d dropped", len(got), dropped)
	}
	if u := workspace.ParseUnlistedCitations(raw); len(u) != workspace.MaxUnverified || u[0] != 1 {
		t.Fatalf("%v", u)
	}
}

func TestTheStoreCheckAlsoRefusesWhatTheFollowerWouldNotKeepOfKnowledgeAndUnlisted(t *testing.T) {
	ok := workspace.KnowledgeSource{N: 3, Title: "t", DocumentID: "d"}
	if err := workspace.ValidRunEvidence(nil, nil, []workspace.KnowledgeSource{ok}, []int{9}); err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]workspace.KnowledgeSource{
		"n zero": {N: 0, Title: "t", DocumentID: "d"}, "no document": {N: 1, Title: "t"}, "dirty title": {N: 1, Title: "a\u202eb", DocumentID: "d"},
		"dirty where": {N: 1, Title: "t", DocumentID: "d", Where: "a\nb"}, "long source": {N: 1, Title: "t", DocumentID: "d", Source: strings.Repeat("s", 65)},
	} {
		if workspace.ValidRunEvidence(nil, nil, []workspace.KnowledgeSource{k}, nil) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if workspace.ValidRunEvidence(nil, nil, []workspace.KnowledgeSource{ok, ok}, nil) == nil {
		t.Error("a repeated number accepted")
	}
	if workspace.ValidRunEvidence(nil, nil, nil, []int{0}) == nil || workspace.ValidRunEvidence(nil, nil, nil, []int{4, 4}) == nil {
		t.Error("bad unlisted accepted")
	}
	// the same n in the web list and the knowledge list is the host's fault; it is kept and shown flagged, never resolved here
	if err := workspace.ValidRunEvidence([]workspace.RunSource{{N: 3, Title: "t", URL: "https://a.example/"}}, nil, []workspace.KnowledgeSource{ok}, nil); err != nil {
		t.Fatalf("an n in both lists is kept as given: %v", err)
	}
}

// --- idp.telos.host 1.14.0 (ADR-0001 D36): the structured locator of a knowledge source ---

func knowledgeOf(t *testing.T, entry string) (workspace.KnowledgeSource, int) {
	t.Helper()
	know, dropped := workspace.ParseKnowledgeSources(json.RawMessage(`{"knowledgeSources":[` + entry + `]}`))
	if len(know) != 1 {
		t.Fatalf("the source itself is dropped (%d dropped): %s", dropped, entry)
	}
	return know[0], dropped
}

func TestAKnowledgeSourceKeepsItsLocatorAsTheHostGaveIt(t *testing.T) {
	k, _ := knowledgeOf(t, `{"n":1,"title":"Handbook","documentId":"d1","where":"page 3","locator":{"headings":["Clearance","Times [2]"],"page":3,"slide":2,"sheet":"Q3","range":"A12:F40","table":"T1"},"cited":true}`)
	l := k.Locator
	if l == nil || len(l.Headings) != 2 || l.Headings[1] != "Times [2]" || l.Page != 3 || l.Slide != 2 || l.Sheet != "Q3" || l.Range != "A12:F40" || l.Table != "T1" {
		t.Fatalf("%+v", l)
	}
	// strings are the document's own words: kept exactly (a cleaned heading would no longer equal the outline's), only shown as text
	k, _ = knowledgeOf(t, `{"n":1,"title":"t","documentId":"d1","locator":{"headings":["A\u202eB","tab\there"]}}`)
	if k.Locator == nil || k.Locator.Headings[0] != "A\u202eB" || k.Locator.Headings[1] != "tab\there" {
		t.Fatalf("%+v", k.Locator)
	}
	// stored as it is read: the same bytes come back from the item's column
	raw, _ := json.Marshal(k)
	var back workspace.KnowledgeSource
	if err := json.Unmarshal(raw, &back); err != nil || back.Locator == nil || back.Locator.Headings[0] != "A\u202eB" {
		t.Fatalf("%v %+v", err, back)
	}
	if err := k.Valid(); err != nil {
		t.Fatal(err)
	}
}

func TestARunOfAnOlderHostHasNoLocator(t *testing.T) {
	k, _ := knowledgeOf(t, `{"n":1,"title":"t","documentId":"d1","where":"p.1"}`)
	if k.Locator != nil {
		t.Fatalf("%+v", k.Locator)
	}
	raw, _ := json.Marshal(k)
	if strings.Contains(string(raw), "locator") {
		t.Fatalf("an item without a locator has no such field: %s", raw)
	}
}

func TestALocatorThatIsNotOneIsLeftOutAndTheSourceStays(t *testing.T) {
	long := strings.Repeat("x", 501)
	bad := []string{
		`{}`, `[]`, `"page 3"`, `null`, `5`,
		`{"page":0}`, `{"page":-1}`, `{"page":1073741825}`, `{"page":1.5}`, `{"page":"3"}`, `{"slide":0}`,
		`{"headings":[]}`, `{"headings":[""]}`, `{"headings":"A"}`, `{"headings":[1]}`, `{"headings":["` + long + `"]}`,
		`{"headings":["1","2","3","4","5","6","7","8","9","10","11","12","13","14","15","16","17"]}`,
		`{"headings":["a\u0000b"]}`, `{"sheet":""}`, `{"sheet":"` + long + `"}`, `{"table":"a\u0000"}`,
		`{"range":"a1:b2"}`, `{"range":"A1"}`, `{"range":"A1:B2 "}`, `{"range":"AAAA1:B2"}`,
		`{"page":3,"extra":1}`,
		// a locator whose strings are valid one by one but which is too large to keep with a hundred others in one column
		`{"headings":["` + strings.Repeat("y", 500) + `","` + strings.Repeat("y", 500) + `","` + strings.Repeat("y", 500) + `","` + strings.Repeat("y", 500) + `","` + strings.Repeat("y", 500) + `"]}`,
	}
	for _, loc := range bad {
		k, _ := knowledgeOf(t, `{"n":1,"title":"t","documentId":"d1","where":"p.1","locator":`+loc+`}`)
		if k.Locator != nil || k.Where != "p.1" || k.DocumentID != "d1" {
			t.Errorf("%.60s: %+v", loc, k)
		}
	}
	good := []string{`{"page":1073741824}`, `{"headings":["` + strings.Repeat("z", 500) + `"]}`, `{"slide":1}`, `{"sheet":"S","range":"A1:ZZZ99999"}`}
	for _, loc := range good {
		if k, _ := knowledgeOf(t, `{"n":1,"title":"t","documentId":"d1","locator":`+loc+`}`); k.Locator == nil {
			t.Errorf("%.60s was left out", loc)
		}
	}
}

func TestTheStoreRefusesALocatorThatIsNotOne(t *testing.T) {
	ok := workspace.KnowledgeSource{N: 1, Title: "t", DocumentID: "d1", Locator: &workspace.SourceLocator{Page: 3}}
	if err := workspace.ValidRunEvidence(nil, nil, []workspace.KnowledgeSource{ok}, nil); err != nil {
		t.Fatal(err)
	}
	for _, l := range []workspace.SourceLocator{{}, {Page: -1}, {Headings: []string{"a\x00b"}}, {Range: "bad"}, {Headings: make([]string, 17)}} {
		l := l
		k := ok
		k.Locator = &l
		if err := workspace.ValidRunEvidence(nil, nil, []workspace.KnowledgeSource{k}, nil); err == nil {
			t.Errorf("%+v was accepted", l)
		}
	}
}
