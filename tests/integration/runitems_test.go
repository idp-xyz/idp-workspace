package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"idp-workspace/internal/runs"
)

// A run's item reaches its last state whatever the action is called and whatever the model answers (ADR-0001 D68, F1-F3): the follower against the
// real table, whose CHECKs and encoding are what refused the item before.
func TestRunItemsReachTheTable(t *testing.T) {
	e := newEnv(t)
	wsID := e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US operations"})["workspaceId"].(string)
	e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{}})
	finished := `{"type":"RUN_FINISHED"}`
	say := func(text string) []string { // the text as it stands in the event: \u0000 is an escape there, an invalid byte is itself
		return []string{`{"type":"TEXT_MESSAGE_START","messageId":"m"}`, `{"type":"TEXT_MESSAGE_CONTENT","messageId":"m","delta":"` + text + `"}`, `{"type":"TEXT_MESSAGE_END","messageId":"m"}`, finished}
	}
	long := strings.Repeat("单", 200)
	han := strings.Repeat("字", 2000)
	for i, c := range []struct {
		name, title string
		events      []string
		suffix      string
		summary     string
	}{
		{"2000 Chinese characters", "T", say(han), " — finished", han},
		{"2000 Chinese characters after one byte", "T", say("a" + han), " — finished", "a" + han},
		{"2000 Chinese characters after two bytes", "T", say("ab" + han), " — finished", "ab" + han},
		{"5000 Chinese characters after one byte", "T", say("a" + strings.Repeat("字", 5000)), " — finished", "a" + strings.Repeat("字", 3899) + "…"},
		{"a NUL and an invalid byte", "T", say("a\\u0000b\xffc"), " — finished", "ab\uFFFDc"},
		{"a title of 200 Chinese characters, finished", long, []string{finished}, " — finished", "The run finished without a text answer."},
		{"a title of 200 Chinese characters, failed", long, []string{`{"type":"RUN_ERROR","code":"RUN_TIMEOUT","message":"m"}`}, " — failed", "RUN_TIMEOUT m"},
		{"a title of 200 Chinese characters, lost", long, nil, " — result unavailable", ""},
		{"a title of 285 ASCII characters, lost", strings.Repeat("a", 285), nil, " — result unavailable", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/events") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for n, ev := range c.events {
					_, _ = io.WriteString(w, fmt.Sprintf("id: %d\ndata: ", n+1)+ev+"\n\n")
				}
			}))
			defer srv.Close()
			var log bytes.Buffer
			f := &runs.Follower{Store: e.store, Endpoint: srv.URL, MaxWait: 5 * time.Second, Log: slog.New(slog.NewTextHandler(&log, nil))}
			r := runs.Run{Tenant: e.tenantA, Workspace: wsID, Subject: "bob", Token: "tok", RunID: fmt.Sprintf("ws_items_%d", i), Title: c.title}
			if err := f.Started(t.Context(), r); err != nil {
				t.Errorf("the item of the start: %v", err)
			}
			f.Follow(r)
			var title, summary string
			for _, x := range e.must(200, "GET", "/v1/workspaces/us-ops/inbox?kind=run", "bob", nil)["items"].([]any) {
				if it := x.(map[string]any); it["externalRef"] == "run:"+r.RunID {
					title, _ = it["title"].(string)
					summary, _ = it["summary"].(string)
				}
			}
			if !strings.HasSuffix(title, c.suffix) || utf8.RuneCountInString(title) > 300 {
				t.Fatalf("the item is %.60q…, want%q; the log: %s", title, c.suffix, log.String())
			}
			if c.summary != "" && summary != c.summary {
				t.Errorf("the summary has %d characters: %.60q", utf8.RuneCountInString(summary), summary)
			}
			if _, err := json.Marshal(summary); err != nil || !utf8.ValidString(summary) {
				t.Errorf("the summary is not UTF-8")
			}
		})
	}
}
