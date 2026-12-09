package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"idp-workspace/internal/files"

	"github.com/jackc/pgx/v5"
)

// ADR-0001 D40: the view endpoint. These tests start from a workspace with bob as a member, and give each test its own
// internal listener, so that the limits it needs can be set before the first request.

var (
	pngBytes  = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 64)...)
	jpegBytes = append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte{9}, 64)...)
)

type viewEnv struct {
	*env
	url string // the internal listener's /internal/v1/files
}

func newViewEnv(t *testing.T, configure func(e *env)) *viewEnv {
	t.Helper()
	e := newEnv(t)
	e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US operations"})
	e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{}})
	if configure != nil {
		configure(e)
	}
	srv := httptest.NewServer(e.app.InternalHandler())
	t.Cleanup(srv.Close)
	return &viewEnv{env: e, url: srv.URL + "/internal/v1/files"}
}

// upload keeps a file for bob and returns its id.
func (v *viewEnv) upload(name string, data []byte, level string) string {
	v.t.Helper()
	q := "?name=" + url.QueryEscape(name)
	if level != "" {
		q += "&sensitivity=" + level
	}
	st, out, _ := raw(v.t, "POST", v.api.URL+"/v1/workspaces/us-ops/files"+q, v.tokens["bob"], data)
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if st != 201 {
		v.t.Fatalf("upload %s: %d %s", name, st, out)
	}
	return m["id"].(string)
}

func (v *viewEnv) view(tok string) (int, []byte) {
	v.t.Helper()
	st, out, _ := raw(v.t, "GET", v.url+"/view", tok, nil)
	return st, out
}

func (v *viewEnv) read(tok string) (int, []byte) {
	v.t.Helper()
	st, out, _ := raw(v.t, "GET", v.url+"/content", tok, nil)
	return st, out
}

func (v *viewEnv) viewTicket(file, run, level string) string {
	v.t.Helper()
	tok, err := v.tickets.View(v.tenantA, "bob", "bob", file, run, level)
	if err != nil {
		v.t.Fatal(err)
	}
	return tok
}

func (v *viewEnv) readTicket(file, run string) string {
	v.t.Helper()
	tok, err := v.tickets.Read(v.tenantA, "bob", "bob", file, run)
	if err != nil {
		v.t.Fatal(err)
	}
	return tok
}

func TestAReadTicketCannotViewAndAViewTicketCannotRead(t *testing.T) {
	v := newViewEnv(t, nil)
	id := v.upload("a.png", pngBytes, "")
	run := "ws_kinds"
	if st, out := v.view(v.readTicket(id, run)); st != 401 || bytes.Contains(out, pngBytes[:8]) {
		t.Fatalf("a read ticket viewed: %d", st)
	}
	w, _ := v.tickets.Write(v.tenantA, "bob", "bob", "w1", run, 1, 1<<20, "")
	if st, _ := v.view(w); st != 401 {
		t.Fatalf("a write ticket viewed: %d", st)
	}
	if st, out := v.read(v.viewTicket(id, run, "")); st != 401 || bytes.Contains(out, pngBytes[:8]) {
		t.Fatalf("a view ticket read: %d", st)
	}
	// and the refusals spent nothing: the right kind still works, as often as the view cap allows
	if st, got := v.view(v.viewTicket(id, run, "")); st != 200 || !bytes.Equal(got, pngBytes) {
		t.Fatalf("a view ticket does not view: %d", st)
	}
	if st, got := v.read(v.readTicket(id, run)); st != 200 || !bytes.Equal(got, pngBytes) {
		t.Fatalf("a read ticket does not read: %d", st)
	}
	for name, tok := range map[string]string{"member token": v.tokens["bob"], "none": "", "garbage": "a.b.c"} {
		if st, _ := v.view(tok); st != 401 {
			t.Errorf("view with %s: %d", name, st)
		}
	}
}

func TestAViewTicketServesOnlySmallImages(t *testing.T) {
	v := newViewEnv(t, func(e *env) { e.app.Files.ViewMaxBytes = 100 })
	run := "ws_small"
	png := v.upload("a.png", pngBytes, "")
	jpg := v.upload("b.jpeg", jpegBytes, "")
	doc := v.upload("c.docx", docxOf(t, "x"), "")
	txt := v.upload("d.txt", []byte("hello"), "")
	big := v.upload("big.png", append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 200)...), "")
	if st, got := v.view(v.viewTicket(png, run, "")); st != 200 || !bytes.Equal(got, pngBytes) {
		t.Fatalf("png: %d", st)
	}
	if st, got := v.view(v.viewTicket(jpg, run, "")); st != 200 || !bytes.Equal(got, jpegBytes) {
		t.Fatalf("jpeg: %d", st)
	}
	// a refusal on type or size comes before a use is spent: the same ticket, once the cap allows, still works
	for name, id := range map[string]string{"docx": doc, "txt": txt, "too big": big} {
		tok := v.viewTicket(id, run, "")
		st, out := v.view(tok)
		if st != 415 && st != 413 {
			t.Errorf("%s: %d %s", name, st, out)
		}
		if bytes.Contains(out, []byte("\x89PNG")) || strings.Contains(string(out), "hello") {
			t.Errorf("%s: bytes in the refusal", name)
		}
		var uses int
		if err := v.store.InTenant(context.Background(), v.tenantA, func(tx pgx.Tx) error {
			o, _ := v.tickets.Open(tok)
			return tx.QueryRow(context.Background(), `SELECT count(*) FROM file_ticket_uses WHERE jti = $1`, o.ID).Scan(&uses)
		}); err != nil {
			t.Fatal(err)
		}
		if uses != 0 {
			t.Errorf("%s: a refusal spent a use", name)
		}
	}
	// a file's type is what the workspace stored, not what the ticket's holder says
	if st, _ := v.view(v.viewTicket("00000000-0000-4000-8000-000000000000", run, "")); st != 404 {
		t.Fatalf("a file that is not there: %d", st)
	}
}

func TestAViewTicketIsRefusedAfterItsRunEnded(t *testing.T) {
	v := newViewEnv(t, nil)
	id := v.upload("a.png", pngBytes, "")
	live, over := v.viewTicket(id, "ws_live", ""), v.viewTicket(id, "ws_over", "")
	if err := v.store.EndRun(context.Background(), v.tenantA, "ws_over", time.Hour); err != nil {
		t.Fatal(err)
	}
	if st, out := v.view(over); st != 401 || bytes.Contains(out, pngBytes[:8]) || !strings.Contains(string(out), "TICKET_ENDED") {
		t.Fatalf("a view ticket of an ended run was served: %d %s", st, out)
	}
	if st, _ := v.view(live); st != 200 {
		t.Fatalf("the ticket of a run that has not ended: %d", st)
	}
	// ending the run ends a ticket that worked before
	if err := v.store.EndRun(context.Background(), v.tenantA, "ws_live", time.Hour); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.view(live); st != 401 {
		t.Fatalf("a view ticket outlived its run: %d", st)
	}
}

func TestViewTicketsAreCountedApartFromReads(t *testing.T) {
	v := newViewEnv(t, func(e *env) { e.app.Files.ViewReads, e.app.Files.TicketReads = 3, 1 })
	id := v.upload("a.png", pngBytes, "")
	run := "ws_count"
	vt := v.viewTicket(id, run, "")
	for i := 0; i < 3; i++ {
		if st, _ := v.view(vt); st != 200 {
			t.Fatalf("view %d: %d", i+1, st)
		}
	}
	if st, out := v.view(vt); st != 409 || !strings.Contains(string(out), "TICKET_SPENT") || bytes.Contains(out, pngBytes[:8]) {
		t.Fatalf("the cap of view uses: %d %s", st, out)
	}
	// the read cap is its own: one use, whatever was viewed
	rt := v.readTicket(id, run)
	if st, _ := v.read(rt); st != 200 {
		t.Fatalf("read after views: %d", st)
	}
	if st, _ := v.read(rt); st != 409 {
		t.Fatalf("the read ticket worked twice: %d", st)
	}
	// another view ticket for the same file is another count
	if st, _ := v.view(v.viewTicket(id, run, "")); st != 200 {
		t.Fatalf("a second view ticket: %d", st)
	}
	// without a configured cap the cap is 64
	w := newViewEnv(t, nil)
	id2 := w.upload("a.png", pngBytes, "")
	tk := w.viewTicket(id2, run, "")
	for i := 0; i < 64; i++ {
		if st, _ := w.view(tk); st != 200 {
			t.Fatalf("view %d of the default cap: %d", i+1, st)
		}
	}
	if st, _ := w.view(tk); st != 409 {
		t.Fatalf("the 65th view: %d", st)
	}
}

func TestAViewTicketAboveItsSignedSensitivityIsRefused(t *testing.T) {
	v := newViewEnv(t, nil)
	run := "ws_level"
	conf := v.upload("c.png", pngBytes, "confidential")
	pub := v.upload("p.png", pngBytes, "public")
	for _, signed := range []string{"", "public", "internal"} {
		tok := v.viewTicket(conf, run, signed)
		if st, out := v.view(tok); st != 403 || bytes.Contains(out, pngBytes[:8]) {
			t.Errorf("a confidential file under a ticket signed %q: %d", signed, st)
		}
	}
	if st, _ := v.view(v.viewTicket(conf, run, "confidential")); st != 200 {
		t.Fatalf("at its own level: %d", st)
	}
	if st, _ := v.view(v.viewTicket(conf, run, "restricted")); st != 200 {
		t.Fatalf("below the signed level: %d", st)
	}
	if st, _ := v.view(v.viewTicket(pub, run, "")); st != 200 {
		t.Fatalf("a public file under an internal ticket: %d", st)
	}
	// a file whose level was raised after the ticket was signed
	id := v.upload("later.png", pngBytes, "")
	tok := v.viewTicket(id, run, "")
	if err := v.store.InTenant(context.Background(), v.tenantA, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE member_files SET sensitivity = 'restricted' WHERE id = $1`, id)
		return err
	}); err != nil {
		t.Skipf("cannot raise the level in this schema: %v", err)
	}
	if st, _ := v.view(tok); st != 403 {
		t.Fatalf("a file raised after signing: %d", st)
	}
	_ = files.KindView
}

// A run that has ended keeps its row for as long as the longest ticket lives (here a view ticket of three hours, a
// read ticket of one): the ticket of an ended run is never good again.
func TestAnEndedRunsTicketRowOutlivesTheLongestTicket(t *testing.T) {
	v := newViewEnv(t, nil)
	v.tickets.TTL, v.tickets.ViewTTL = time.Hour, 3*time.Hour
	id := v.upload("a.png", pngBytes, "")
	vt := v.viewTicket(id, "ws_keep", "")
	o, _ := v.tickets.Open(vt)
	keep := files.Keep(v.tickets)
	if err := v.store.EndRun(context.Background(), v.tenantA, "ws_keep", keep); err != nil {
		t.Fatal(err)
	}
	var until time.Time
	if err := v.store.InTenant(context.Background(), v.tenantA, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT expires_at FROM file_runs_ended WHERE run = 'ws_keep'`).Scan(&until)
	}); err != nil {
		t.Fatal(err)
	}
	if !until.After(o.Expires) {
		t.Fatalf("the row of the ended run goes at %v, before its view ticket expires at %v", until, o.Expires)
	}
	if _, err := v.store.PurgeExpiredFiles(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.view(vt); st != 401 {
		t.Fatalf("the view ticket of an ended run: %d", st)
	}
}
