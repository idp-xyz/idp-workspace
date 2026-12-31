package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"
	_ "time/tzdata" // the image has no zone data of its own (ADR-0001 D130)
)

// ScheduleRule says when a schedule is due (ADR-0001 D130): on days of the week (1 is Monday, 7 is Sunday) or on one day of every month, at one to four
// times of the day, in a time zone. It is no cron expression.
type ScheduleRule struct {
	Days     []int    `json:"days,omitempty"`
	MonthDay MonthDay `json:"monthDay,omitempty"`
	At       []string `json:"at"`
	TZ       string   `json:"tz"`
}

// MonthDay is a day every month has, 1 to 28, or LastDay; 0 is none.
type MonthDay int

// LastDay is the last day of a month, "last" in JSON.
const LastDay MonthDay = -1

// MarshalJSON implements json.Marshaler.
func (d MonthDay) MarshalJSON() ([]byte, error) {
	if d == LastDay {
		return []byte(`"last"`), nil
	}
	return []byte(strconv.Itoa(int(d))), nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (d *MonthDay) UnmarshalJSON(raw []byte) error {
	if string(raw) == `"last"` {
		*d = LastDay
		return nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil || n < 1 || n > 28 {
		return errors.New(`monthDay must be 1 to 28 or "last"`)
	}
	*d = MonthDay(n)
	return nil
}

const (
	maxScheduleTimes = 4
	minScheduleGap   = 60 // minutes between two times of a day
)

var timeOfDay = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

func minutes(at string) int {
	h, _ := strconv.Atoi(at[:2])
	m, _ := strconv.Atoi(at[3:])
	return h*60 + m
}

// zoneName is an IANA name as a browser gives it, "Area/City", or UTC: no abbreviation, no offset, nothing that names the server's own zone.
var zoneName = regexp.MustCompile(`^(UTC|[A-Z][A-Za-z]*(/[A-Za-z0-9_+-]+){1,2})$`)

func (r ScheduleRule) zone() (*time.Location, error) {
	if zoneName.MatchString(r.TZ) {
		if loc, err := time.LoadLocation(r.TZ); err == nil {
			return loc, nil
		}
	}
	return nil, errors.New("tz must be the IANA name of a time zone, such as Europe/Berlin")
}

// Check says what is wrong with a rule, and puts its days and times in order.
func (r *ScheduleRule) Check() error {
	if (len(r.Days) == 0) == (r.MonthDay == 0) {
		return errors.New("a rule has either days or monthDay")
	}
	slices.Sort(r.Days)
	for i, d := range r.Days {
		if d < 1 || d > 7 {
			return errors.New("days are 1 (Monday) to 7 (Sunday)")
		}
		if i > 0 && r.Days[i-1] == d {
			return fmt.Errorf("day %d is there twice", d)
		}
	}
	if r.MonthDay != 0 && r.MonthDay != LastDay && (r.MonthDay < 1 || r.MonthDay > 28) {
		return errors.New(`monthDay must be 1 to 28 or "last"`)
	}
	if len(r.At) < 1 || len(r.At) > maxScheduleTimes {
		return fmt.Errorf("at has 1 to %d times of the day", maxScheduleTimes)
	}
	for _, at := range r.At {
		if !timeOfDay.MatchString(at) {
			return errors.New("a time of the day is written HH:MM, 00:00 to 23:59")
		}
	}
	slices.Sort(r.At)
	for i := 1; i < len(r.At); i++ {
		if minutes(r.At[i])-minutes(r.At[i-1]) < minScheduleGap {
			return fmt.Errorf("two times of a day must be at least %d minutes apart", minScheduleGap)
		}
	}
	_, err := r.zone()
	return err
}

// Next is the first time the rule is due strictly after a moment; the zero time when the rule is not one Check takes.
func (r ScheduleRule) Next(after time.Time) time.Time {
	loc, err := r.zone()
	if err != nil {
		return time.Time{}
	}
	// The calendar is counted in UTC, where every day has 24 hours; only a moment of it is put into the zone. The day before is looked at as well: when a
	// whole day is left out, its times fall on the start of the next one.
	y, m, d := after.In(loc).Date()
	for n := -1; n <= 63; n++ {
		day := time.Date(y, m, d+n, 0, 0, 0, 0, time.UTC)
		if !r.on(day) {
			continue
		}
		for _, at := range r.At { // in order, and so are the moments
			if due := inZone(day.Add(time.Duration(minutes(at))*time.Minute), loc); due.After(after) {
				return due
			}
		}
	}
	return time.Time{}
}

func (r ScheduleRule) on(day time.Time) bool {
	switch r.MonthDay {
	case 0:
		return slices.Contains(r.Days, (int(day.Weekday())+6)%7+1)
	case LastDay:
		return day.AddDate(0, 0, 1).Day() == 1
	}
	return day.Day() == int(r.MonthDay)
}

// inZone is the first moment at which the clocks of a zone show a time or a later one: the time itself, the first of the two when the clocks were put
// back over it, and the moment they were put forward when they never showed it. time.Date promises neither.
func inZone(wall time.Time, loc *time.Location) time.Time {
	for from := wall.Add(-48 * time.Hour).In(loc); ; {
		_, offset := from.Zone()
		_, end := from.ZoneBounds()
		at := wall.Add(-time.Duration(offset) * time.Second)
		if at.Before(from) {
			return from
		}
		if end.IsZero() || at.Before(end) {
			return at.In(loc)
		}
		from = end
	}
}
