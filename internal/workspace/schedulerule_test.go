package workspace_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"idp-workspace/internal/workspace"
)

func ruleOf(t *testing.T, raw string) workspace.ScheduleRule {
	t.Helper()
	var r workspace.ScheduleRule
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	if err := r.Check(); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return r
}

// T11 (D130): the instants are written by hand, in UTC. Berlin goes to summer time on 2027-03-28 at 02:00 (01:00 UTC) and back on 2026-10-25 at 03:00
// (01:00 UTC); New York on 2027-03-14 at 02:00 (07:00 UTC) and back on 2026-11-01 at 02:00 (06:00 UTC).
func TestWhenAScheduleIsDue(t *testing.T) {
	const every = `"days":[1,2,3,4,5,6,7]`
	for _, c := range []struct {
		name, rule, after string
		want              []string // one after the other
	}{
		{"every day", `{` + every + `,"at":["08:00"],"tz":"Asia/Shanghai"}`, "2026-12-31T00:00:00Z", []string{"2027-01-01T00:00:00Z", "2027-01-02T00:00:00Z"}},
		{"a moment before it is due", `{` + every + `,"at":["08:00"],"tz":"Asia/Shanghai"}`, "2026-12-30T23:59:59.999Z", []string{"2026-12-31T00:00:00Z"}},
		{"Monday, Wednesday, Friday", `{"days":[1,3,5],"at":["08:00"],"tz":"Asia/Shanghai"}`, "2026-12-31T03:00:00Z", []string{"2027-01-01T00:00:00Z", "2027-01-04T00:00:00Z", "2027-01-06T00:00:00Z"}},
		{"Sunday is 7", `{"days":[7],"at":["10:00"],"tz":"UTC"}`, "2026-12-31T00:00:00Z", []string{"2027-01-03T10:00:00Z", "2027-01-10T10:00:00Z"}},
		{"the weekday is the zone's, not UTC's", `{"days":[1],"at":["01:00"],"tz":"Asia/Shanghai"}`, "2027-01-02T00:00:00Z", []string{"2027-01-03T17:00:00Z"}},
		{"four times a day, in any order", `{` + every + `,"at":["20:00","06:00","12:00","07:00"],"tz":"UTC"}`, "2026-12-31T06:00:00Z", []string{"2026-12-31T07:00:00Z", "2026-12-31T12:00:00Z", "2026-12-31T20:00:00Z", "2027-01-01T06:00:00Z"}},

		{"Berlin, the hour that is left out: the first moment after it", `{` + every + `,"at":["02:30"],"tz":"Europe/Berlin"}`, "2027-03-27T12:00:00Z", []string{"2027-03-28T01:00:00Z", "2027-03-29T00:30:00Z"}},
		{"Berlin, the hour that comes twice: the first one only", `{` + every + `,"at":["02:30"],"tz":"Europe/Berlin"}`, "2026-10-24T12:00:00Z", []string{"2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"}},
		{"Berlin, asked between the two", `{` + every + `,"at":["02:30"],"tz":"Europe/Berlin"}`, "2026-10-25T00:30:00Z", []string{"2026-10-26T01:30:00Z"}},
		{"Berlin, 08:00 stays 08:00", `{` + every + `,"at":["08:00"],"tz":"Europe/Berlin"}`, "2027-03-27T00:00:00Z", []string{"2027-03-27T07:00:00Z", "2027-03-28T06:00:00Z", "2027-03-29T06:00:00Z"}},
		{"Berlin, two times that fall on one moment count once", `{` + every + `,"at":["02:00","03:00"],"tz":"Europe/Berlin"}`, "2027-03-27T12:00:00Z", []string{"2027-03-28T01:00:00Z", "2027-03-29T00:00:00Z", "2027-03-29T01:00:00Z"}},
		{"New York, the hour that is left out", `{` + every + `,"at":["02:30"],"tz":"America/New_York"}`, "2027-03-13T12:00:00Z", []string{"2027-03-14T07:00:00Z", "2027-03-15T06:30:00Z"}},
		{"New York, the hour that comes twice", `{` + every + `,"at":["01:30"],"tz":"America/New_York"}`, "2026-10-31T12:00:00Z", []string{"2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"}},
		{"New York, the end of the hour that comes twice is once there", `{` + every + `,"at":["02:00"],"tz":"America/New_York"}`, "2026-10-31T12:00:00Z", []string{"2026-11-01T07:00:00Z"}},
		{"half an hour of summer time (Lord Howe)", `{` + every + `,"at":["02:15"],"tz":"Australia/Lord_Howe"}`, "2026-10-03T00:00:00Z", []string{"2026-10-03T15:30:00Z", "2026-10-04T15:15:00Z"}},
		{"midnight is left out (Beirut)", `{` + every + `,"at":["00:00"],"tz":"Asia/Beirut"}`, "2027-03-27T00:00:00Z", []string{"2027-03-27T22:00:00Z", "2027-03-28T21:00:00Z"}},
		{"a whole day is left out (Apia, 2011-12-30)", `{` + every + `,"at":["12:00"],"tz":"Pacific/Apia"}`, "2011-12-29T00:00:00Z", []string{"2011-12-29T22:00:00Z", "2011-12-30T10:00:00Z", "2011-12-30T22:00:00Z"}},

		{"the 28th, in February too", `{"monthDay":28,"at":["09:00"],"tz":"UTC"}`, "2027-01-28T09:00:00Z", []string{"2027-02-28T09:00:00Z", "2027-03-28T09:00:00Z"}},
		{"the last day of every month", `{"monthDay":"last","at":["09:00"],"tz":"UTC"}`, "2027-01-15T00:00:00Z", []string{"2027-01-31T09:00:00Z", "2027-02-28T09:00:00Z", "2027-03-31T09:00:00Z", "2027-04-30T09:00:00Z"}},
		{"the last day of February in a leap year", `{"monthDay":"last","at":["09:00"],"tz":"UTC"}`, "2028-02-28T10:00:00Z", []string{"2028-02-29T09:00:00Z"}},
		{"the last day of the year", `{"monthDay":"last","at":["23:59"],"tz":"Asia/Shanghai"}`, "2026-12-31T00:00:00Z", []string{"2026-12-31T15:59:00Z", "2027-01-31T15:59:00Z"}},
		{"a month from the moment it was due", `{"monthDay":1,"at":["08:00"],"tz":"Asia/Shanghai"}`, "2026-12-01T00:00:00Z", []string{"2027-01-01T00:00:00Z"}},
		{"a zone that was given another name", `{` + every + `,"at":["08:00"],"tz":"Asia/Calcutta"}`, "2026-12-31T03:00:00Z", []string{"2027-01-01T02:30:00Z"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := ruleOf(t, c.rule)
			at, _ := time.Parse(time.RFC3339Nano, c.after)
			for i, want := range c.want {
				got := r.Next(at)
				if got.UTC().Format(time.RFC3339Nano) != want {
					t.Fatalf("number %d after %s: %s, want %s", i+1, at.UTC().Format(time.RFC3339Nano), got.UTC().Format(time.RFC3339Nano), want)
				}
				at = got
			}
		})
	}
}

// Whatever the day, the next time is later, within the longest wait a rule can have, and in the zone it is one of the times asked for unless a clock
// was put forward over it.
func TestTheNextTimeIsAlwaysLater(t *testing.T) {
	for _, zone := range []string{"Europe/Berlin", "America/New_York", "Asia/Shanghai", "Australia/Lord_Howe", "America/Santiago", "UTC"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		daily := ruleOf(t, `{"days":[1,2,3,4,5,6,7],"at":["02:30"],"tz":"`+zone+`"}`)
		monthly := ruleOf(t, `{"monthDay":"last","at":["02:30"],"tz":"`+zone+`"}`)
		odd := 0
		for at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); at.Year() < 2028; at = at.Add(7 * time.Hour) {
			d, m := daily.Next(at), monthly.Next(at)
			if !d.After(at) || d.Sub(at) > 25*time.Hour+30*time.Minute || !m.After(at) || m.Sub(at) > 32*24*time.Hour {
				t.Fatalf("%s after %s: %s and %s", zone, at, d, m)
			}
			if d.In(loc).Format("15:04") != "02:30" {
				odd++
			}
			if last := m.In(loc); last.AddDate(0, 0, 1).Day() != 1 {
				t.Fatalf("%s: %s is not the last day of a month", zone, last)
			}
		}
		if odd > 16 { // two springs, and the moments of a day before them
			t.Errorf("%s: %d times that are not 02:30", zone, odd)
		}
	}
}

func TestARuleIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ rule, says string }{
		"no day":                    {`{"at":["08:00"],"tz":"UTC"}`, "days or monthDay"},
		"an empty list of days":     {`{"days":[],"at":["08:00"],"tz":"UTC"}`, "days or monthDay"},
		"both":                      {`{"days":[1],"monthDay":1,"at":["08:00"],"tz":"UTC"}`, "days or monthDay"},
		"day 0":                     {`{"days":[0],"at":["08:00"],"tz":"UTC"}`, "1 (Monday) to 7"},
		"day 8":                     {`{"days":[8],"at":["08:00"],"tz":"UTC"}`, "1 (Monday) to 7"},
		"a day twice":               {`{"days":[1,1],"at":["08:00"],"tz":"UTC"}`, "twice"},
		"no time":                   {`{"days":[1],"at":[],"tz":"UTC"}`, "1 to 4 times"},
		"five times":                {`{"days":[1],"at":["01:00","03:00","05:00","07:00","09:00"],"tz":"UTC"}`, "1 to 4 times"},
		"a time that is none":       {`{"days":[1],"at":["24:00"],"tz":"UTC"}`, "HH:MM"},
		"a time without a zero":     {`{"days":[1],"at":["8:00"],"tz":"UTC"}`, "HH:MM"},
		"a time with a line end":    {`{"days":[1],"at":["08:00\n"],"tz":"UTC"}`, "HH:MM"},
		"59 minutes apart":          {`{"days":[1],"at":["08:00","08:59"],"tz":"UTC"}`, "60 minutes"},
		"the same time twice":       {`{"days":[1],"at":["08:00","08:00"],"tz":"UTC"}`, "60 minutes"},
		"no zone":                   {`{"days":[1],"at":["08:00"],"tz":""}`, "time zone"},
		"the server's own zone":     {`{"days":[1],"at":["08:00"],"tz":"Local"}`, "time zone"},
		"a zone that is none":       {`{"days":[1],"at":["08:00"],"tz":"Asia/Atlantis"}`, "time zone"},
		"a path for a zone":         {`{"days":[1],"at":["08:00"],"tz":"../../etc/passwd"}`, "time zone"},
		"an offset is not a zone":   {`{"days":[1],"at":["08:00"],"tz":"+08:00"}`, "time zone"},
		"the 29th":                  {`{"monthDay":29,"at":["08:00"],"tz":"UTC"}`, "monthDay"},
		"the 0th":                   {`{"monthDay":0,"at":["08:00"],"tz":"UTC"}`, "monthDay"},
		"a word that is not last":   {`{"monthDay":"first","at":["08:00"],"tz":"UTC"}`, "monthDay"},
		"a fraction of a day":       {`{"monthDay":1.5,"at":["08:00"],"tz":"UTC"}`, "monthDay"},
		"minus one is not \"last\"": {`{"monthDay":-1,"at":["08:00"],"tz":"UTC"}`, "monthDay"},
	} {
		var r workspace.ScheduleRule
		err := json.Unmarshal([]byte(c.rule), &r)
		if err == nil {
			err = r.Check()
		}
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want it to speak of %q", name, err, c.says)
		}
		if !(workspace.ScheduleRule{}).Next(time.Now()).IsZero() {
			t.Error("a rule that is none has a next time")
		}
	}
}

// What is stored is in order, and is read again as it was written.
func TestARuleIsStoredInOrder(t *testing.T) {
	for raw, want := range map[string]string{
		`{"days":[5,1,3],"at":["20:00","08:00"],"tz":"Asia/Shanghai"}`: `{"days":[1,3,5],"at":["08:00","20:00"],"tz":"Asia/Shanghai"}`,
		`{"monthDay":"last","at":["08:00"],"tz":"UTC"}`:                `{"monthDay":"last","at":["08:00"],"tz":"UTC"}`,
		`{"monthDay":28,"at":["08:00","09:00"],"tz":"UTC"}`:            `{"monthDay":28,"at":["08:00","09:00"],"tz":"UTC"}`,
	} {
		got, _ := json.Marshal(ruleOf(t, raw))
		if string(got) != want {
			t.Errorf("%s is stored as %s", raw, got)
		}
	}
}
