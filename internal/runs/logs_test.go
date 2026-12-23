package runs

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"idp-workspace/internal/runs/runstest"
)

// D104: an idp-host address that no request can be made for. The run is a field of both lines, and the address does not say it again, nor the event
// that was read last.
func TestARunThatCannotBeReadIsLoggedWithoutTheAddressesPath(t *testing.T) {
	const run, why = "run_7f3a", `parse http://idp-host.internal:8450: invalid URL escape "%zz"`
	s := newTable()
	f, round := recovery(s, runstest.New(t))
	f.Endpoint = "http://idp-host.internal:8450/%zz"
	var log bytes.Buffer
	f.Log = slog.New(slog.NewJSONHandler(&log, nil))
	for msg, do := range map[string]func(){
		"the run could not be followed":           func() { f.Follow(runOf(run)) },
		"a run's item was not brought up to date": func() { s.stuck(t, run, stateRunning, "x", nil); round() },
	} {
		log.Reset()
		do()
		var line map[string]any
		if err := json.Unmarshal(log.Bytes(), &line); err != nil {
			t.Fatalf("%s: not one line: %v: %s", msg, err, log.String())
		}
		if line["msg"] != msg || line["run"] != run || line["error"] != why || strings.Count(log.String(), run) != 1 {
			t.Errorf("%s: the log: %s", msg, log.String())
		}
	}
}
