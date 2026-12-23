package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"idp-workspace/internal/files"
)

// ADR-0001 D101: a question in a conversation carries view tickets for the images of its earlier questions.

type conversation struct {
	*h6
	names map[string]string // file id -> what the test calls it
}

func newConversation(t *testing.T, view, earlier bool) *conversation {
	h := newH6(t)
	h.setup()
	h.installOffice()
	h.a.Files.QuotaFiles = 50
	h.a.Dispatcher.FileView, h.a.Dispatcher.EarlierImages = view, earlier
	return &conversation{h6: h, names: map[string]string{}}
}

// put keeps a file for who; the name's extension says what it is.
func (c *conversation) put(who, name, level string) string {
	c.t.Helper()
	data := pngBytes
	switch {
	case strings.HasSuffix(name, ".jpg"):
		data = jpegBytes
	case strings.HasSuffix(name, ".txt"):
		data = []byte("text of " + name)
	}
	q := "?name=" + url.QueryEscape(name)
	if level != "" {
		q += "&sensitivity=" + level
	}
	st, out, _ := raw(c.t, "POST", c.env.api.URL+"/v1/workspaces/us-ops/files"+q, c.env.tokens[who], data)
	var f map[string]any
	_ = json.Unmarshal(out, &f)
	if st != 201 {
		c.t.Fatalf("upload %s: %d %s", name, st, out)
	}
	c.names[f["id"].(string)] = name
	return f["id"].(string)
}

// ask is h6's askWith; a question without files has an empty list, not null.
func (c *conversation) ask(who, thread, message string, ids ...string) (string, string) {
	c.t.Helper()
	return c.askWith(who, thread, message, append([]string{}, ids...)...)
}

// offered are the earlier images a run was started with, by the test's names, each ticket checked; ok is false when the key was not sent at all.
func (c *conversation) offered(who, run string) (names []string, ok bool) {
	c.t.Helper()
	c.host.mu.Lock()
	raw, ok := c.host.options[run]["idp.host/earlierImages"]
	c.host.mu.Unlock()
	if !ok {
		return nil, false
	}
	var list []struct{ Ref, ViewTicket string }
	if err := json.Unmarshal(raw, &list); err != nil {
		c.t.Fatal(err)
	}
	for _, x := range list {
		tk, err := c.tickets.Open(x.ViewTicket)
		if err != nil || tk.Kind != files.KindView || tk.File != x.Ref || tk.Run != run || tk.Owner != who || tk.Tenant != c.tenantA {
			c.t.Fatalf("the ticket of %s is %+v (%v)", c.names[x.Ref], tk, err)
		}
		n := c.names[x.Ref]
		if tk.Sensitivity != "" {
			n += "@" + tk.Sensitivity
		}
		names = append(names, n)
	}
	return names, true
}

func TestAFollowUpCarriesTheImagesOfTheConversation(t *testing.T) {
	c := newConversation(t, true, true)
	want := func(what, who, run string, names ...string) {
		t.Helper()
		got, ok := c.offered(who, run)
		if !reflect.DeepEqual(got, names) || ok != (len(names) > 0) {
			t.Errorf("%s: %v (sent: %v), want %v", what, got, ok, names)
		}
	}
	a, b, doc := c.put("bob", "a.png", ""), c.put("bob", "b.jpg", "confidential"), c.put("bob", "notes.txt", "")
	thread, first := c.ask("bob", "", "what is this?", a, doc, b)
	want("the first question", "bob", first)
	_, second := c.ask("bob", thread, "and the colour?")
	want("the follow-up: in the order they were sent, images only, with the level of now", "bob", second, "a.png", "b.jpg@confidential")

	// newest first, a file once at its newest place, four at most
	d, e, f := c.put("bob", "d.png", ""), c.put("bob", "e.png", ""), c.put("bob", "f.png", "")
	_, third := c.ask("bob", thread, "and these?", d, a)
	want("a question with images of its own is told of the earlier ones as well", "bob", third, "a.png", "b.jpg@confidential")
	_, fourth := c.ask("bob", thread, "these two?", e, f)
	want("after the third", "bob", fourth, "d.png", "a.png", "b.jpg@confidential")
	_, fifth := c.ask("bob", thread, "all of them")
	want("after the fourth", "bob", fifth, "e.png", "f.png", "d.png", "a.png")
	_, run := c.ask("bob", thread, "this one once more", b)
	want("... whatever is attached again: idp-host leaves out what the run has of its own", "bob", run, "e.png", "f.png", "d.png", "a.png")
	_, run = c.ask("bob", thread, "and?")
	want("a file that was sent twice is where it was sent last", "bob", run, "b.jpg@confidential", "e.png", "f.png", "d.png")

	// another conversation of bob's, another member with the thread's id, and an unknown thread have none of them
	other, run := c.ask("bob", "", "something else")
	want("a new conversation", "bob", run)
	_, run = c.ask("bob", other, "still something else")
	want("a conversation without images", "bob", run)
	_, run = c.ask("carol", thread, "whose are these?")
	want("another member in that thread", "carol", run)

	// what is no longer the member's to show: deleted, expired, held back by idp-host
	c.env.must(204, "DELETE", "/v1/workspaces/us-ops/files/"+e, "bob", nil)
	c.exec(`UPDATE member_files SET expires_at = now() - interval '1 minute' WHERE id = $1`, f)
	c.exec(`UPDATE run_files SET withheld = true WHERE file_id = $1`, d)
	_, run = c.ask("bob", thread, "and now?")
	want("after a deletion, an expiry and a withheld one", "bob", run, "b.jpg@confidential", "a.png")
	// a file that is another member's now is not bob's to show
	c.exec(`UPDATE member_files SET owner = 'carol' WHERE id = $1`, a)
	_, run = c.ask("bob", thread, "and now again?")
	want("after one changed hands", "bob", run, "b.jpg@confidential")

	// the stored work context names the thread as well as a question that names it itself
	c.env.must(200, "PUT", "/v1/workspaces/us-ops/context", "bob", map[string]any{"thread": thread})
	out := c.env.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", map[string]any{"app": "office", "action": "office.run", "input": map[string]any{"message": "from the context"}})
	want("the thread of the work context", "bob", out["result"].(map[string]any)["id"].(string), "b.jpg@confidential")

	// a lookup that fails does not fail the question: it is asked without the pictures
	c.exec(`REVOKE SELECT ON run_files FROM idp_ws_app`)
	if _, err := c.store.EarlierImages(context.Background(), c.tenantA, c.workspaceID(), "bob", thread, 4); err == nil {
		t.Fatal("the control: the lookup should fail now")
	}
	_, run = c.ask("bob", thread, "does it still answer?")
	want("a lookup that fails", "bob", run)
	c.exec(`GRANT SELECT ON run_files TO idp_ws_app`)
	_, run = c.ask("bob", thread, "and with it again?")
	want("the lookup is back", "bob", run, "b.jpg@confidential")
}

// A5: an idp-host that does not know the option answers 422 to it, so nothing of it is sent until the operator says so, whatever the view tickets of
// new attachments do.
func TestTheEarlierImagesNeedTheirOwnSwitch(t *testing.T) {
	for name, sw := range map[string][2]bool{"its switch off": {true, false}, "the view tickets off": {false, true}} {
		c := newConversation(t, sw[0], sw[1])
		thread, _ := c.ask("bob", "", "what is this?", c.put("bob", "a.png", ""))
		_, run := c.ask("bob", thread, "and the colour?")
		c.host.mu.Lock()
		opts := c.host.options[run]
		c.host.mu.Unlock()
		if len(opts) != 1 || opts["idp.host/delivery"] == nil {
			t.Errorf("%s: the options of the follow-up are %v", name, fmt.Sprint(opts))
		}
	}
}
