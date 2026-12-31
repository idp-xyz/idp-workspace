package integration

// D129 to D132 over HTTP: what the web page and an administrator use.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"idp-workspace/internal/schedule/scheduletest"
)

const schedulesPath = "/v1/workspaces/us-ops/schedules"

func wanted(name string) map[string]any {
	return map[string]any{"app": "orders", "action": "order.review", "name": name, "input": map[string]any{"message": "Which orders are late?"},
		"rule": map[string]any{"days": []int{1, 2, 3, 4, 5, 6, 7}, "at": []string{"12:00"}, "tz": "Asia/Shanghai"}}
}

func but(m map[string]any, kv ...any) map[string]any {
	raw, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == nil {
			delete(out, kv[i].(string))
		} else {
			out[kv[i].(string)] = kv[i+1]
		}
	}
	return out
}

// at says whether an answer's time is the moment, in whatever zone it is written.
func at(got any, want string) bool {
	text, _ := got.(string)
	a, err := time.Parse(time.RFC3339Nano, text)
	b, _ := time.Parse(time.RFC3339Nano, want)
	return err == nil && a.Equal(b)
}

func (s *schedules) refused(status int, want, method, path, who string, body any, headers ...string) {
	s.t.Helper()
	st, out := s.call(method, path, who, body, headers...)
	if st != status || code(out) != want {
		s.t.Errorf("%s %s as %s with %v: %d %s, want %d %s", method, path, who, body, st, code(out), status, want)
	}
}

// The whole life of a schedule as a member has it.
func TestSchedulesOverHTTP(t *testing.T) {
	s := newSchedules(t)
	if me := s.must(200, "GET", "/v1/me", "bob", nil); me["schedules"] != true {
		t.Errorf("/v1/me: %v", me)
	}
	if got := s.must(200, "GET", "/v1/schedules/grant", "bob", nil); got["state"] != "none" || got["held"] != false || len(got) != 2 {
		t.Errorf("before a consent: %v", got)
	}
	// made before there is a consent: it is kept and waits
	made := s.must(201, "POST", schedulesPath, "bob", wanted("晨报"), "Idempotency-Key", "k-1")
	id := made["scheduleId"].(string)
	if made["status"] != "paused" || made["pausedCode"] != "no_grant" || made["nextDue"] != nil || made["version"] != 1.0 || made["input"].(map[string]any)["message"] != "Which orders are late?" {
		t.Errorf("made: %v", made)
	}
	st, again, head := s.callH("POST", schedulesPath, "bob", wanted("晨报"), "Idempotency-Key", "k-1")
	if st != 200 || again["scheduleId"] != id || head.Get("Idempotent-Replayed") != "true" {
		t.Errorf("the same request again: %d %v %v", st, again, head)
	}
	s.refused(409, "CONFLICT", "POST", schedulesPath, "bob", wanted("other"), "Idempotency-Key", "k-1")
	s.refused(409, "SCHEDULE_NO_GRANT", "POST", schedulesPath+"/"+id+"/run", "bob", nil)

	// the consent
	address := s.must(200, "POST", "/v1/schedules/grant", "bob", nil)["url"].(string)
	u, _ := url.Parse(address)
	q := u.Query()
	if q.Get("client_id") != scheduletest.ClientID || q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != scheduletest.Callback {
		t.Errorf("the address: %s", address)
	}
	finish := map[string]any{"code": s.idp.Consent("bob", "s1", q.Get("code_challenge")), "state": q.Get("state"), "iss": "https://login.example/realms/idp", "error": ""}
	s.refused(400, "SCHEDULE_GRANT_STATE_INVALID", "POST", "/v1/schedules/grant/finish", "carol", finish) // somebody else's state is nobody's
	got := s.must(200, "POST", "/v1/schedules/grant/finish", "bob", finish)
	if got["state"] != "active" || got["grantedAt"] == nil || !at(got["expiresAt"], "2027-03-31T03:00:00Z") {
		t.Errorf("after the consent: %v", got)
	}
	s.refused(400, "SCHEDULE_GRANT_STATE_INVALID", "POST", "/v1/schedules/grant/finish", "bob", finish)
	list := s.must(200, "GET", schedulesPath, "bob", nil)["schedules"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["status"] != "active" || !at(list[0].(map[string]any)["nextDue"], "2026-12-31T04:00:00Z") {
		t.Errorf("the consent does not let it go on: %v", list)
	}

	// run now
	st, first, _ := s.callH("POST", schedulesPath+"/"+id+"/run", "bob", nil, "Idempotency-Key", "r-1")
	if st != 201 || first["status"] != "due" || first["origin"] != "manual" || first["runId"] != nil {
		t.Errorf("run now: %d %v", st, first)
	}
	if st, again, head := s.callH("POST", schedulesPath+"/"+id+"/run", "bob", nil, "Idempotency-Key", "r-1"); st != 200 || again["firingId"] != first["firingId"] || head.Get("Idempotent-Replayed") != "true" {
		t.Errorf("run now again: %d %v", st, again)
	}
	s.refused(409, "SCHEDULE_RUNNING", "POST", schedulesPath+"/"+id+"/run", "bob", map[string]any{})
	s.w.Once(s.ctx)
	s.becomes("bob", id, "running")
	run := s.agents.Runs()[0]
	fired := s.must(200, "GET", schedulesPath+"/"+id+"/firings", "bob", nil)["firings"].([]any)
	if len(fired) != 1 || fired[0].(map[string]any)["runId"] != run.ID || fired[0].(map[string]any)["threadId"] != run.Thread {
		t.Errorf("the firings: %v", fired)
	}
	s.agents.Finish(run.ID, "ok")
	s.becomes("bob", id, "done")

	// changes
	got = s.must(200, "PATCH", schedulesPath+"/"+id, "bob", map[string]any{"name": "晚报", "rule": map[string]any{"monthDay": "last", "at": []string{"18:30"}, "tz": "Asia/Shanghai"}}, "If-Match", fmt.Sprint(s.get("bob", id).Version))
	if got["name"] != "晚报" || !at(got["nextDue"], "2026-12-31T10:30:00Z") || got["rule"].(map[string]any)["monthDay"] != "last" {
		t.Errorf("changed: %v", got)
	}
	s.refused(409, "CONFLICT", "PATCH", schedulesPath+"/"+id, "bob", map[string]any{"name": "x"}, "If-Match", "1")
	if got = s.must(200, "PATCH", schedulesPath+"/"+id, "bob", map[string]any{"status": "paused"}); got["status"] != "paused" || got["pausedCode"] != nil || got["nextDue"] != nil {
		t.Errorf("paused: %v", got)
	}
	if got = s.must(200, "PATCH", schedulesPath+"/"+id, "bob", map[string]any{"status": "active", "input": map[string]any{"message": "And now?"}}); got["status"] != "active" || got["input"].(map[string]any)["message"] != "And now?" {
		t.Errorf("resumed: %v", got)
	}
	for what, body := range map[string]map[string]any{"nothing": {}, "a state": {"status": "running"}, "a name": {"name": " "}, "times": {"rule": map[string]any{"days": []int{8}, "at": []string{"12:00"}, "tz": "UTC"}}} {
		if st, out := s.call("PATCH", schedulesPath+"/"+id, "bob", body); st != 422 || code(out) != "INVALID" {
			t.Errorf("a change of %s: %d %v", what, st, out)
		}
	}
	s.refused(422, "INVALID_INPUT", "PATCH", schedulesPath+"/"+id, "bob", map[string]any{"input": map[string]any{"messages": "x"}})
	s.refused(400, "BAD_REQUEST", "PATCH", schedulesPath+"/"+id, "bob", map[string]any{"subject": "carol"})

	// somebody else's
	for _, c := range []struct{ method, path string }{{"GET", ""}, {"PATCH", ""}, {"DELETE", ""}, {"POST", "/run"}, {"GET", "/firings"}} {
		var body any
		if c.method == "PATCH" {
			body = map[string]any{"name": "mine"}
		}
		s.refused(404, "NOT_FOUND", c.method, schedulesPath+"/"+id+c.path, "carol", body)
		s.refused(404, "NOT_FOUND", c.method, schedulesPath+"/"+id+c.path, "dan", body)
		s.refused(404, "NOT_FOUND", c.method, schedulesPath+"/not-an-id"+c.path, "bob", body)
	}
	if list := s.must(200, "GET", schedulesPath, "carol", nil)["schedules"].([]any); len(list) != 0 {
		t.Errorf("carol reads %v", list)
	}

	// the end of the consent
	got = s.must(200, "DELETE", "/v1/schedules/grant", "bob", nil)
	if got["state"] != "none" || got["expiresAt"] != nil || s.idp.Alive("bob") != 0 {
		t.Errorf("stopped: %v, %d are alive", got, s.idp.Alive("bob"))
	}
	if got := s.must(200, "GET", schedulesPath+"/"+id, "bob", nil); got["pausedCode"] != "no_grant" {
		t.Errorf("after the end: %v", got)
	}
	if st, out := s.call("DELETE", schedulesPath+"/"+id, "bob", nil); st != 204 || out != nil {
		t.Errorf("deleted: %d %v", st, out)
	}
	s.refused(404, "NOT_FOUND", "GET", schedulesPath+"/"+id, "bob", nil)

	// what was done is in the record, without a word of it
	audit := fmt.Sprint(s.must(200, "GET", "/api/v1/audit?limit=200", "alice", nil)["events"])
	for _, action := range []string{"schedule.create", "schedule.change", "schedule.run", "schedule.delete", "schedule.grant"} {
		if !strings.Contains(audit, action) {
			t.Errorf("no %s in the audit", action)
		}
	}
	for _, word := range []string{"晨报", "晚报", "orders are late", "And now", q.Get("state"), finish["code"].(string)} {
		if strings.Contains(audit, word) || strings.Contains(s.log.String(), word) {
			t.Errorf("the audit or the log has %q", word)
		}
	}
}

// What a schedule is not made of.
func TestAScheduleThatIsRefused(t *testing.T) {
	s := newSchedules(t)
	manifest := strings.Replace(scheduledManifest("1.2.0"), `"name": "orders"`, `"name": "office"`, 1)
	manifest = strings.Replace(manifest, `"properties": {"message": {"type": "string", "minLength": 1}}`, `"properties": {"message": {"type": "string", "minLength": 1}, "attachments": {"type": "array", "items": {"type": "string", "format": "idp-file"}}}`, 1)
	manifest = strings.Replace(manifest, `"actions.invoke"]`, `"actions.invoke", "identity.token"]`, 1)
	s.must(201, "POST", "/api/v1/apps", "alice", manifest)
	s.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/office", "alice", map[string]any{"version": "1.2.0", "config": map[string]any{"region": "us"}})
	rule := func(kv ...any) map[string]any { return but(wanted("n")["rule"].(map[string]any), kv...) }
	for _, c := range []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"no name", but(wanted("n"), "name", nil), 422, "INVALID"},
		{"a name of spaces", wanted("  "), 422, "INVALID"},
		{"a name of 81", wanted(strings.Repeat("字", 81)), 422, "INVALID"},
		{"no rule", but(wanted("n"), "rule", nil), 422, "INVALID"},
		{"no zone", but(wanted("n"), "rule", rule("tz", nil)), 422, "INVALID"},
		{"a zone that is none", but(wanted("n"), "rule", rule("tz", "Mars/Base")), 422, "INVALID"},
		{"an offset", but(wanted("n"), "rule", rule("tz", "+08:00")), 422, "INVALID"},
		{"days and a day of the month", but(wanted("n"), "rule", rule("monthDay", 3)), 422, "INVALID"},
		{"no time", but(wanted("n"), "rule", rule("at", []string{})), 422, "INVALID"},
		{"a time that is none", but(wanted("n"), "rule", rule("at", []string{"25:00"})), 422, "INVALID"},
		{"a field nobody knows", but(wanted("n"), "every", "5m"), 400, "BAD_REQUEST"},
		{"input that does not fit", but(wanted("n"), "input", map[string]any{"messages": "x"}), 422, "INVALID_INPUT"},
		{"an action that has a webhook", but(wanted("n"), "action", "order.hold", "input", map[string]any{"orderId": "1", "reason": "x"}), 409, "NOT_SCHEDULABLE"},
		{"an action there is not", but(wanted("n"), "action", "order.nothing"), 404, "ACTION_NOT_FOUND"},
		{"an app there is not", but(wanted("n"), "app", "nothing"), 404, "APP_NOT_INSTALLED"},
		{"a file", but(wanted("n"), "app", "office", "input", map[string]any{"message": "x", "attachments": []string{"0f8fad5b-d9cb-469f-a165-70867728950e"}}), 422, "INVALID_INPUT"},
	} {
		if st, out := s.call("POST", schedulesPath, "bob", c.body); st != c.status || code(out) != c.code {
			t.Errorf("%s: %d %v, want %d %s", c.name, st, out, c.status, c.code)
		}
	}
	s.must(201, "POST", schedulesPath, "bob", but(wanted(strings.Repeat("字", 80)), "app", "office"))
	s.refused(422, "INVALID", "POST", schedulesPath, "bob", wanted("n"), "Idempotency-Key", strings.Repeat("k", 201))
	s.refused(403, "FORBIDDEN", "POST", schedulesPath, "ann", wanted("n")) // an administrator who is not in the workspace
	s.refused(404, "NOT_FOUND", "POST", schedulesPath, "dan", wanted("n"))
	s.refused(404, "NOT_FOUND", "GET", schedulesPath, "erin", nil)
	// an app's own token is none of a member's
	tok := s.must(201, "POST", "/v1/workspaces/us-ops/apps/office/token", "bob", map[string]any{})
	s.tokens["the app"], _ = tok["token"].(string)
	if s.tokens["the app"] == "" {
		t.Fatalf("no token: %v", tok)
	}
	for _, c := range []struct{ method, path string }{{"GET", schedulesPath}, {"POST", schedulesPath}, {"POST", "/v1/schedules/grant"}, {"GET", "/v1/schedules/grant"}, {"GET", "/v1/admin/schedules"}} {
		s.refused(401, "UNAUTHENTICATED", c.method, c.path, "the app", nil)
	}
	// the same action in a release that does not say it may
	s.must(201, "POST", "/api/v1/apps", "alice", strings.Replace(scheduledManifest("1.3.0"), `"schedulable": true, `, "", 1))
	s.must(200, "PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", map[string]any{"version": "1.3.0", "config": map[string]any{"region": "us"}})
	s.refused(409, "NOT_SCHEDULABLE", "POST", schedulesPath, "bob", wanted("n"))
}

// D132: what may run on a schedule is said by the release, and only of what can.
func TestAManifestThatSaysSchedulable(t *testing.T) {
	s := newSchedules(t)
	base := strings.Replace(scheduledManifest("2.0.0"), `"schedulable": true, `, "", 1)
	for _, c := range []struct {
		name, from, to string
		status         int
	}{
		{"an action that starts a run", `"target": {"kind": "host.run"`, `"schedulable": true, "target": {"kind": "host.run"`, 201},
		{"a decision", `"target": {"kind": "eer.decision", "decision": "approve"`, `"schedulable": true, "target": {"kind": "eer.decision", "decision": "approve"`, 422},
		{"a webhook", `"target": {"kind": "webhook"`, `"schedulable": true, "target": {"kind": "webhook"`, 422},
		{"an action that wants a file", `"target": {"kind": "host.run", "agent": "order-assistant"},
     "input": {"type": "object", "required": ["message"], "properties": {`, `"schedulable": true, "target": {"kind": "host.run", "agent": "order-assistant"},
     "input": {"type": "object", "required": ["message", "sheet"], "properties": {"sheet": {"type": "string", "format": "idp-file"}, `, 422},
		{"an action that may have a file", `"target": {"kind": "host.run", "agent": "order-assistant"},
     "input": {"type": "object", "required": ["message"], "properties": {`, `"schedulable": true, "target": {"kind": "host.run", "agent": "order-assistant"},
     "input": {"type": "object", "required": ["message"], "properties": {"sheet": {"type": "string", "format": "idp-file"}, `, 201},
	} {
		if !strings.Contains(base, c.from) {
			t.Fatalf("%s: the manifest has changed", c.name)
		}
		m := strings.Replace(strings.Replace(base, c.from, c.to, 1), `"version": "2.0.0"`, fmt.Sprintf(`"version": "2.0.%d"`, len(c.name)), 1)
		if st, out := s.call("POST", "/api/v1/apps", "alice", m); st != c.status || st == 422 && code(out) != "INVALID_MANIFEST" {
			t.Errorf("%s: %d %v", c.name, st, out)
		}
	}
	// the page learns it from the list of the apps
	if apps := fmt.Sprint(s.must(200, "GET", "/v1/workspaces/us-ops/apps", "bob", nil)); strings.Count(apps, "schedulable:true") != 1 {
		t.Errorf("the apps: %s", apps)
	}
}

// 4.5: an administrator sees who, when and how often, not what, and holds a member.
func TestWhatAnAdministratorSeesAndDoes(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	made := s.must(201, "POST", schedulesPath, "bob", wanted("secret name"))
	id := made["scheduleId"].(string)
	s.must(201, "POST", schedulesPath+"/"+id+"/run", "bob", nil)
	s.w.Once(s.ctx)
	s.becomes("bob", id, "running")
	view := s.must(200, "GET", "/v1/admin/schedules", "ann", nil)
	if text := fmt.Sprint(view); strings.Contains(text, "secret name") || strings.Contains(text, "late") {
		t.Errorf("an administrator reads what the member asks: %s", text)
	}
	m := view["members"].([]any)[0].(map[string]any)
	o := view["schedules"].([]any)[0].(map[string]any)
	if m["subject"] != "bob" || m["grant"] != "active" || m["active"] != 1.0 || m["started"] != 1.0 || o["subject"] != "bob" || o["lastStatus"] != "running" || o["started"] != 1.0 {
		t.Errorf("the view: %v", view)
	}
	for _, who := range []string{"bob", "svc-eer"} {
		if who == "svc-eer" {
			s.tokens[who], _ = identityTokenOf(s, who, "ws-producer")
		}
		s.refused(403, "FORBIDDEN", "GET", "/v1/admin/schedules", who, nil)
		s.refused(403, "FORBIDDEN", "PUT", "/v1/admin/schedules/members/bob", who, map[string]any{"held": false})
	}
	s.refused(403, "FORBIDDEN", "GET", "/v1/schedules/grant", "svc-eer", nil)
	s.refused(422, "INVALID", "PUT", "/v1/admin/schedules/members/bob", "ann", map[string]any{})
	s.refused(400, "BAD_REQUEST", "PUT", "/v1/admin/schedules/members/bob", "ann", map[string]any{"held": "yes"})
	if got := s.must(200, "PUT", "/v1/admin/schedules/members/bob", "ann", map[string]any{"held": true}); got["held"] != true || got["subject"] != "bob" {
		t.Errorf("held: %v", got)
	}
	if got := s.must(200, "GET", "/v1/schedules/grant", "bob", nil); got["held"] != true {
		t.Errorf("the member is not told: %v", got)
	}
	s.refused(409, "SCHEDULES_HELD", "POST", schedulesPath, "bob", wanted("another"))
	s.refused(409, "SCHEDULES_HELD", "POST", schedulesPath+"/"+id+"/run", "bob", nil)
	// another tenant's administrator sees and holds nothing here
	if view := s.must(200, "GET", "/v1/admin/schedules", "erin", nil); len(view["members"].([]any)) != 0 || len(view["schedules"].([]any)) != 0 {
		t.Errorf("another tenant reads %v", view)
	}
	s.must(200, "PUT", "/v1/admin/schedules/members/bob", "erin", map[string]any{"held": false})
	if got := s.must(200, "GET", "/v1/schedules/grant", "bob", nil); got["held"] != true {
		t.Error("another tenant's administrator let them go on")
	}
}

func identityTokenOf(s *schedules, who, role string) (string, error) {
	s.idp.Put(scheduletest.User{Name: who, Sub: "sub-of-" + who, Tenant: s.tenantA, Roles: []string{role}})
	return s.idp.Token(who, "shell-"+who), nil
}

// The switch: off there is no route and no page, and what was there is kept.
func TestSchedulesAreOffWithoutASetting(t *testing.T) {
	s := newEnv(t)
	s.orders()
	if me := s.must(200, "GET", "/v1/me", "bob", nil); me["schedules"] != false {
		t.Errorf("/v1/me: %v", me)
	}
	for _, c := range []struct{ method, path string }{{"GET", schedulesPath}, {"POST", schedulesPath}, {"GET", "/v1/schedules/grant"}, {"POST", "/v1/schedules/grant"}, {"GET", "/v1/admin/schedules"}} {
		req, _ := http.NewRequest(c.method, s.api.URL+c.path, nil)
		req.Header.Set("Authorization", "Bearer "+s.tokens["bob"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 404 && resp.StatusCode != 405 {
			t.Errorf("%s %s: %d", c.method, c.path, resp.StatusCode)
		}
	}
	resp, err := http.Get(s.api.URL + "/schedules/callback?code=x&state=y")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("the callback page: %d", resp.StatusCode)
	}
	if strings.Contains(s.metrics(), "idp_workspace_schedule") {
		t.Error("measured while it is off")
	}
}

// The callback page is the shell's, never kept, and carries nothing.
func TestTheCallbackPage(t *testing.T) {
	s := newSchedules(t)
	resp, err := http.Get(s.api.URL + "/schedules/callback?code=CODE&state=STATE")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
}

// What the service says of the schedules to who watches it.
func TestTheMetricsOfTheSchedules(t *testing.T) {
	s := newSchedules(t)
	s.w.Count = s.app.CountFiring
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	s.becomesMetric(`idp_workspace_schedule_lag_seconds`, "0")
	s.becomesMetric(`idp_workspace_schedule_grants{state="active"}`, "1")
	s.becomesMetric(`idp_workspace_schedule_grants{state="refused"}`, "0")
	s.clock.Add(75 * time.Minute) // due, and nobody looks
	s.becomesMetric(`idp_workspace_schedule_lag_seconds`, "900")
	s.agents.Set(func(k *scheduletest.HostKnobs) { k.Autorun = true })
	s.w.Once(s.ctx)
	s.becomes("bob", sc.ID, "done")
	s.becomesMetric(`idp_workspace_schedule_lag_seconds`, "0")
	s.becomesMetric(`idp_workspace_schedule_firings_total{state="running",code=""}`, "1")
	s.becomesMetric(`idp_workspace_schedule_firings_total{state="done",code=""}`, "1")
	s.idp.Withdraw("bob")
	s.clock.Add(24 * time.Hour)
	s.w.Once(s.ctx)
	s.becomesFirst("bob", sc.ID, "skipped/grant_refused")
	s.becomesMetric(`idp_workspace_schedule_firings_total{state="skipped",code="grant_refused"}`, "1")
	s.becomesMetric(`idp_workspace_schedule_grants{state="refused"}`, "1")
	if strings.Contains(s.metrics(), "bob") {
		t.Error("a member's name is measured")
	}
}

func (s *schedules) becomesMetric(name, want string) {
	s.t.Helper()
	s.env.becomes(name, want)
}
