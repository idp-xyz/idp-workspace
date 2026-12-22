package runs

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"idp-workspace/internal/runs/runstest"
)

// T5 (ADR-0001 D80): idp-host's words for a failed run may name an address. The item does not; an answer keeps its links and its lines, and so do
// the names of the files.
func TestTheSummaryOfAFailedRunNamesNoAddress(t *testing.T) {
	const words = `tools/list failed: Post \"http://idp-mcp.internal:8250/mcp\": dial tcp 10.0.3.4:8250: connect: connection refused`
	const answer = "See http://idp-host:8450/v1 and\n\n- [the site](https://port.example/t)\n- files.internal:9000"
	files := `{"type":"CUSTOM","name":"idp.host/file.delivered","value":{"name":"draft-1:20.docx"}}`
	failed := []string{evStarted, files, `{"type":"RUN_ERROR","code":"TOOL_ERROR","message":"` + words + `"}`}
	const want = "Files delivered: draft-1:20.docx\n\nTOOL_ERROR tools/list failed: Post \"目标系统\": dial tcp 目标系统: connect: connection refused"

	follow := func(events []string) string {
		store := &items{}
		(&Follower{Store: store, Endpoint: host(t, events...).URL, MaxWait: time.Second}).Follow(runOf("run_1"))
		return store.all()[len(store.all())-1].Summary
	}
	if got := follow(failed); got != want {
		t.Errorf("the follower wrote %q", got)
	}
	if got := follow(join([]string{evStarted}, says(answer), []string{evDone})); got != answer {
		t.Errorf("the answer was changed: %q", got)
	}

	h, s := runstest.New(t), newTable()
	h.Set("run_1", runstest.Run{Status: "FAILED", FinishedAt: longAgo(), Events: failed})
	s.stuck(t, "run_1", stateRunning, "x", nil)
	_, round := recovery(s, h)
	round()
	if got := s.get("run_1").Summary; got != want {
		t.Errorf("the recovery wrote %q", got)
	}
}

// ailing is a table of lost items, newest last named first looked at, and a host on which the runs named bad_… answer as answer says.
func ailing(t *testing.T, answer func() int, ids ...string) (*runstest.Host, *inboxTable, *Follower, func(), func(time.Duration)) {
	h, s := runstest.New(t), newTable()
	for i := len(ids) - 1; i >= 0; i-- { // the newest is looked at first
		h.Set(ids[i], finished("ok"))
		s.stuck(t, ids[i], stateRunning, "x", nil)
	}
	h.Before = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "bad_") {
			return false
		}
		switch status := answer(); status {
		case 200:
			return false
		case 0:
			panic(http.ErrAbortHandler) // no answer at all
		default:
			w.WriteHeader(status)
			return true
		}
	}
	f, round := recovery(s, h)
	now := time.Now()
	f.Recovery.Every, f.Recovery.Retry = time.Minute, 5*time.Minute
	f.rounds.nowFunc = func() time.Time { return now }
	return h, s, f, round, func(d time.Duration) { now = now.Add(d) }
}

func repaired(s *inboxTable, id string) bool { return s.get(id).Title == "Ask — finished" }

// T9 (ADR-0001 D82): a run whose status is never answered does not keep the others from being brought up to date.
func TestABadRunDoesNotHoldUpTheOnesBehindIt(t *testing.T) {
	for _, status := range []int{502, 0} {
		for _, bad := range []int{1, 3, 6} {
			ids := []string{}
			for i := range bad {
				ids = append(ids, fmt.Sprintf("bad_%d", i))
			}
			h, s, _, round, pass := ailing(t, func() int { return status }, append(ids, "good")...)
			for n := 1; n <= bad+1; n++ {
				if repaired(s, "good") {
					t.Fatalf("%d bad (%d): repaired before round %d", bad, status, n)
				}
				before := len(h.Requests("good"))
				round()
				if n <= bad && len(h.Requests("good")) != before {
					t.Errorf("%d bad (%d): round %d did not end at a first failure", bad, status, n)
				}
				pass(time.Minute)
			}
			if !repaired(s, "good") {
				t.Errorf("%d bad (%d): not repaired in round %d: %v", bad, status, bad+1, h.Requests(""))
			}
		}
	}
}

// The credential and the limits of idp-host are no run's fault: the round ends there every time, and no run is set aside.
func TestAnAnswerAboutTheCredentialWarnsOfNoRun(t *testing.T) {
	for _, status := range []int{401, 408, 429} {
		h, _, f, round, pass := ailing(t, func() int { return status }, "bad_0", "bad_1")
		for range 4 {
			round()
			pass(time.Minute)
		}
		if n := len(h.Requests("")); n != 4 || len(f.rounds.waiting(bob)) != 0 || len(f.rounds.warned) != 0 {
			t.Errorf("%d: %d requests in four rounds, left out %v, warned %v", status, n, f.rounds.waiting(bob), f.rounds.warned)
		}
	}
}

// idp-host is down for ten rounds, then it is back: everything is brought up to date within the five minutes a run is set aside for.
func TestAfterAnOutageEverythingIsBroughtUpToDate(t *testing.T) {
	ids := []string{}
	for i := range 8 {
		ids = append(ids, fmt.Sprintf("bad_%d", i))
	}
	for _, down := range []int{503, 0} {
		var status atomic.Int64 // read by the host's goroutines
		status.Store(int64(down))
		_, s, f, round, pass := ailing(t, func() int { return int(status.Load()) }, ids...)
		for range 10 {
			round()
			pass(time.Minute)
		}
		if s.written() != "" {
			t.Fatalf("written during the outage: %s", s.written())
		}
		status.Store(200)
		for range 5 {
			round()
			pass(time.Minute)
		}
		for _, id := range ids {
			if !repaired(s, id) {
				t.Errorf("%d: %s is still %q", down, id, s.get(id).Title)
			}
		}
		if len(f.rounds.warned) != 0 {
			t.Errorf("%d: a warning outlived the reading of its run: %v", down, f.rounds.warned)
		}
	}
}

// A run that fails once and is read in the next round is not set aside, and its warning is forgotten: at once when it is read, after an hour when
// nobody looks at it any more.
func TestAWarningEndsWithTheRunsRecovery(t *testing.T) {
	var status atomic.Int64
	status.Store(502)
	answer := func() int { return int(status.Load()) }
	_, s, f, round, pass := ailing(t, answer, "bad_0", "good")
	round()
	if len(f.rounds.warned) != 1 || len(f.rounds.waiting(bob)) != 0 {
		t.Fatalf("after the first failure: warned %v, left out %v", f.rounds.warned, f.rounds.waiting(bob))
	}
	pass(time.Minute)
	status.Store(200)
	round()
	if !repaired(s, "bad_0") || !repaired(s, "good") || len(f.rounds.warned) != 0 {
		t.Errorf("the next round: %s, warned %v", s.written(), f.rounds.warned)
	}

	status.Store(502)
	h, s, f, round, pass := ailing(t, answer, "bad_0", "good")
	round()
	pass(time.Hour)
	round() // the warning is an hour old: this is a first failure again, and the round ends
	if len(h.Requests("good")) != 0 || repaired(s, "good") {
		t.Error("a warning of an hour ago still counts")
	}
	pass(time.Hour)
	f.rounds.begin(Member{"t1", "w1", "carol"}, f.Recovery.withDefaults())
	if len(f.rounds.warned) != 0 {
		t.Errorf("kept: %v", f.rounds.warned)
	}
}
