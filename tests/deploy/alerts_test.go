package deploy

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/api"
	"idp-workspace/internal/connections"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/observability"
	"idp-workspace/internal/workspace"
)

// The alert rules against the service as it is assembled (ADR-0001 D100): a rule for a metric, a label or a value the code does not have can never
// fire, and nothing else would say so - Prometheus takes any name. What the rules mean is promtool's to test (alerts_test.yaml).

const rulesDir = "../../deploy/observability"

type rule struct {
	Record, Alert, Expr string
}

func alertRules(t *testing.T) (rules []rule) {
	t.Helper()
	var f struct {
		Groups []struct{ Rules []rule }
	}
	raw, err := os.ReadFile(filepath.Join(rulesDir, "alerts.yaml"))
	if err == nil {
		err = yaml.Unmarshal(raw, &f)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range f.Groups {
		rules = append(rules, g.Rules...)
	}
	return rules
}

// exported is what the service exports, read from its own /metrics, and the routes it has.
func exported(t *testing.T) (names map[string]string, routes []string) {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1") // never reached: db_up is there and 0
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	m := observability.NewMetrics()
	a := &api.API{Store: &postgres.Store{Pool: pool}, Metrics: m, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Connections: &connections.Service{}, Schedules: &api.Schedules{}, Version: "t"}
	a.Handler()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	names = map[string]string{}
	for _, l := range regexp.MustCompile(`(?m)^# TYPE (\S+) (\S+)$`).FindAllStringSubmatch(rec.Body.String(), -1) {
		names[l[1]] = l[2]
	}
	return names, a.Routes()
}

// labelValues are the labels there are, and the values each can have; nil = not held here (a number, or a name of the deployment's)
func labelValues(routes []string) map[string][]string {
	return map[string][]string{
		"route":   append([]string{"unmatched"}, routes...),
		"outcome": dispatch.Outcomes,
		"target":  {workspace.TargetHostRun, workspace.TargetEERDecision, workspace.TargetWebhook},
		"status":  nil, "le": nil, "version": nil, "instance": nil, // instance is the scrape's
	}
}

var (
	metricName = regexp.MustCompile(`idp_workspace_[a-z0-9_]+`)
	recorded   = regexp.MustCompile(`idp_workspace:[a-z0-9_:]+`)
	matcher    = regexp.MustCompile(`([a-z_]+)(=~|!~|!=|=)"([^"]*)"`)
	grouping   = regexp.MustCompile(`by \(([a-z_, ]+)\)`)
)

func TestAlertRulesReadWhatTheServiceExports(t *testing.T) {
	names, routes := exported(t)
	values := labelValues(routes)
	rules := alertRules(t)
	records := map[string]bool{}
	for _, r := range rules {
		records[r.Record] = true
	}
	seen := map[string]bool{}
	check := func(where, expr string) {
		for _, m := range metricName.FindAllString(expr, -1) {
			base := regexp.MustCompile(`_(bucket|sum|count)$`).ReplaceAllString(m, "")
			if names[m] == "" && names[base] != "histogram" {
				t.Errorf("%s reads %s, which the service does not export", where, m)
			}
			seen[base] = true
		}
		for _, m := range recorded.FindAllString(expr, -1) {
			if !records[m] {
				t.Errorf("%s reads %s, which no rule records", where, m)
			}
		}
		for _, m := range matcher.FindAllStringSubmatch(expr, -1) {
			known, ok := values[m[1]]
			if !ok {
				t.Errorf("%s matches on %s, which is no label of the service", where, m[1])
			}
			alternatives := []string{m[3]}
			if strings.HasSuffix(m[2], "~") {
				alternatives = strings.Split(m[3], "|")
			}
			for _, v := range alternatives {
				if known != nil && !slices.Contains(known, v) {
					t.Errorf("%s: %s=%q is no value the service gives", where, m[1], v)
				}
			}
		}
		for _, m := range grouping.FindAllStringSubmatch(expr, -1) {
			for _, l := range strings.Split(m[1], ", ") {
				if _, ok := values[l]; !ok {
					t.Errorf("%s groups by %s, which is no label of the service", where, l)
				}
			}
		}
	}
	for _, r := range rules {
		check(r.Record+r.Alert, r.Expr)
	}
	for _, m := range []string{"idp_workspace_info", "idp_workspace_db_up", "idp_workspace_http_requests_total", "idp_workspace_http_request_duration_seconds", "idp_workspace_invocations_total", "idp_workspace_schedule_lag_seconds"} {
		if !seen[m] {
			t.Errorf("no rule reads %s: is this test still reading the rules?", m)
		}
	}

	// the series the rules are tested on are the service's too, or a rule could pass on a series that nothing exports; each alert has a case in
	// which it fires and one in which it does not
	var cases struct {
		Tests []struct {
			Name        string
			InputSeries []struct{ Series string } `yaml:"input_series"`
			Alerts      []struct {
				Name string `yaml:"alertname"`
				Exp  []any  `yaml:"exp_alerts"`
			} `yaml:"alert_rule_test"`
		}
	}
	raw, err := os.ReadFile(filepath.Join(rulesDir, "alerts_test.yaml"))
	if err == nil {
		err = yaml.Unmarshal(raw, &cases)
	}
	if err != nil {
		t.Fatal(err)
	}
	fires, quiet := map[string]bool{}, map[string]bool{}
	for _, c := range cases.Tests {
		for _, s := range c.InputSeries {
			if strings.HasPrefix(s.Series, "idp_workspace_") {
				check("the case "+c.Name, s.Series)
			}
		}
		for _, a := range c.Alerts {
			fires[a.Name] = fires[a.Name] || len(a.Exp) > 0
			quiet[a.Name] = quiet[a.Name] || len(a.Exp) == 0
		}
	}
	alerts := 0
	for _, r := range rules {
		if r.Alert == "" {
			continue
		}
		if alerts++; !fires[r.Alert] || !quiet[r.Alert] {
			t.Errorf("%s: fires in a case: %v, stays quiet in one: %v", r.Alert, fires[r.Alert], quiet[r.Alert])
		}
	}
	if alerts != 9 {
		t.Errorf("%d alerts, want the seven of D100, the one of D103 and the one of D131", alerts)
	}
}
