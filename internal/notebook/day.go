package notebook

import (
	"encoding/json"
	"fmt"
	"path"
	"time"
)

const dayLayout = "2006-01-02"

// maxPeriodDays bounds the past and the next days of a period, to ten years.
const maxPeriodDays = 3650

// A period is the value of "is relative to today": days around today. The
// first and the last one count.
type period struct {
	name       string // one of the names of namedDays, or
	past, next int    // so many days with today as the last or the first one
}

func parsePeriod(raw []byte) (period, error) {
	var name string
	if strictDecode(raw, &name) == nil {
		if _, _, ok := namedDays(name, time.Time{}); !ok {
			return period{}, fmt.Errorf("unknown period %q", name)
		}
		return period{name: name}, nil
	}
	var days map[string]int
	if err := strictDecode(raw, &days); err != nil {
		return period{}, fmt.Errorf("a period is a name, past_days or next_days: %w", err)
	}
	p := period{past: days["past_days"], next: days["next_days"]}
	if n := p.past + p.next; len(days) != 1 || n < 1 || n > maxPeriodDays {
		return period{}, fmt.Errorf("a period has past_days or next_days, from 1 to %d", maxPeriodDays)
	}
	return p, nil
}

// days returns the first and the last day of p if today is today.
func (p period) days(today time.Time) (first, last time.Time) {
	switch {
	case p.past > 0:
		return today.AddDate(0, 0, 1-p.past), today
	case p.next > 0:
		return today, today.AddDate(0, 0, p.next-1)
	}
	first, last, _ = namedDays(p.name, today)
	return first, last
}

func namedDays(name string, today time.Time) (first, last time.Time, ok bool) {
	day := func(n int) (time.Time, time.Time, bool) {
		d := today.AddDate(0, 0, n)
		return d, d, true
	}
	// A week starts on Monday for everyone.
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	week := func(n int) (time.Time, time.Time, bool) {
		return monday.AddDate(0, 0, 7*n), monday.AddDate(0, 0, 7*n+6), true
	}
	month := func(n time.Month) (time.Time, time.Time, bool) {
		date := func(m time.Month, d int) time.Time {
			return time.Date(today.Year(), m, d, 0, 0, 0, 0, time.UTC)
		}
		return date(today.Month()+n, 1), date(today.Month()+n+1, 0), true
	}
	switch name {
	case "today":
		return day(0)
	case "yesterday":
		return day(-1)
	case "tomorrow":
		return day(1)
	case "this week":
		return week(0)
	case "last week":
		return week(-1)
	case "next week":
		return week(1)
	case "this month":
		return month(0)
	case "last month":
		return month(-1)
	case "next month":
		return month(1)
	}
	return first, last, false
}

// relative tells whether the rows of v depend on the day.
func (v ViewDef) relative() bool {
	for f := range conditions(v.Filter) {
		if f.Op == IsRelative {
			return true
		}
	}
	return false
}

// On returns v for the day today: a condition relative to today is one between
// the first and the last day of its period. v is valid.
func (v ViewDef) On(today CalendarDate) (ViewDef, error) {
	at, err := time.Parse(dayLayout, string(today))
	if err != nil {
		return v, err
	}
	filters := make([]Filter, 0, len(v.Filter))
	for _, f := range v.Filter {
		f, _, err := f.rebuildPart(func(f Filter) (Filter, bool, error) {
			if f.Op != IsRelative {
				return f, true, nil
			}
			p, err := parsePeriod(f.Value)
			if err != nil {
				return f, false, err
			}
			first, last := p.days(at)
			f.Op = IsBetween
			f.Value, err = json.Marshal([]string{first.Format(dayLayout), last.Format(dayLayout)})
			return f, true, err
		})
		if err != nil {
			return v, err
		}
		filters = append(filters, f)
	}
	v.Filter = filters
	return v, nil
}

// readDay returns the day that today is in a read: the day that it names, the
// day of now in the time zone that it names, or the day of now in UTC. The page
// of a viewer uses the viewer's own day instead.
func readDay(today, zone *string, now time.Time) (CalendarDate, error) {
	switch {
	case today != nil && zone != nil:
		return "", invalidRead("today_and_time_zone")
	case today != nil:
		day, err := time.Parse(dayLayout, *today)
		// The years leave room for every period and for the dates of a cell.
		if err != nil || day.Year() < 1900 || day.Year() > 2999 {
			return "", invalidRead("today")
		}
		return CalendarDate(*today), nil
	case zone != nil:
		// LoadLocation reads "" as UTC, and Local as the zone of the host. Some
		// systems keep that one as localtime beside the names, which are paths.
		at, err := time.LoadLocation(*zone)
		if err != nil || path.Clean(*zone) != *zone || *zone == "Local" || *zone == "localtime" {
			return "", invalidRead("time_zone")
		}
		now = now.In(at)
	default:
		now = now.UTC()
	}
	return CalendarDate(now.Format(dayLayout)), nil
}
