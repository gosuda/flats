package notebook

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"
)

func TestPeriodDays(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/periods.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Today, First, Last string
		Value              json.RawMessage
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) < 100 {
		t.Fatalf("%d periods, err=%v", len(cases), err)
	}
	for _, c := range cases {
		today, err := time.Parse(dayLayout, c.Today)
		if err != nil {
			t.Fatal(err)
		}
		p, err := parsePeriod(c.Value)
		if err != nil {
			t.Fatal(err)
		}
		if first, last := p.days(today); first.Format(dayLayout) != c.First || last.Format(dayLayout) != c.Last {
			t.Errorf("%s on %s: %s to %s, want %s to %s", c.Value, c.Today, first, last, c.First, c.Last)
		}
	}
}

func TestReadDay(t *testing.T) {
	t.Parallel()
	// In Seoul it is already the first day of the leap month's next one.
	now := time.Date(2024, 2, 29, 15, 30, 0, 0, time.UTC)
	for _, c := range []struct{ today, zone, want, reason string }{
		{want: "2024-02-29"},
		{zone: "Asia/Seoul", want: "2024-03-01"},
		{zone: "UTC", want: "2024-02-29"},
		{zone: "Pacific/Pago_Pago", want: "2024-02-29"},
		{today: "2020-02-29", want: "2020-02-29"},
		{today: "1900-01-01", want: "1900-01-01"},
		{today: "2999-12-31", want: "2999-12-31"},
		{today: "1899-12-31", reason: "today"},
		{today: "3000-01-01", reason: "today"},
		{today: "2023-02-29", reason: "today"},
		{today: "2024-2-1", reason: "today"},
		{today: "2024-02-01T00:00:00", reason: "today"},
		{today: "today", reason: "today"},
		{zone: "Local", reason: "time_zone"},
		{zone: "localtime", reason: "time_zone"},
		{zone: "./UTC", reason: "time_zone"}, // also ./localtime
		{zone: "Asia//Seoul", reason: "time_zone"},
		{zone: "Mars/Olympus", reason: "time_zone"},
		{zone: "../etc/passwd", reason: "time_zone"},
		{today: "2024-02-29", zone: "UTC", reason: "today_and_time_zone"},
	} {
		var today, zone *string
		if c.today != "" {
			today = &c.today
		}
		if c.zone != "" {
			zone = &c.zone
		}
		got, err := readDay(today, zone, now.In(time.FixedZone("host", -11*60*60)))
		if c.reason != "" {
			if want := invalidRead(c.reason); err == nil || err.Error() != want.Error() {
				t.Errorf("%+v: err=%v, want %v", c, err, want)
			}
		} else if err != nil || string(got) != c.want {
			t.Errorf("%+v: got %q, err=%v", c, got, err)
		}
	}
	empty := ""
	for _, c := range [][2]*string{{&empty, nil}, {nil, &empty}} {
		if _, err := readDay(c[0], c[1], now); err == nil {
			t.Error("accepted an empty text")
		}
	}
}

func TestViewOnADay(t *testing.T) {
	t.Parallel()
	due, score := Target{Ref: &Ref{ID: "pr_aaaaaaaaaaaaaaaaaaaaaaaaae", Inc: 1}}, Target{Ref: &Ref{ID: "pr_aaaaaaaaaaaaaaaaaaaaaaaaai", Inc: 1}}
	view := ViewDef{Filter: []Filter{
		{Property: score, Op: IsEmpty},
		{Any: []Filter{
			{Property: score, Op: Equal, Value: json.RawMessage(`"1"`)},
			{All: []Filter{{Property: due, Op: IsRelative, Value: json.RawMessage(`{"next_days":2}`)}, {Property: score, Op: IsNotEmpty}}},
		}},
	}}
	before, err := json.Marshal(view.Filter)
	if err != nil {
		t.Fatal(err)
	}
	on, err := view.On("2023-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if !view.relative() || on.relative() {
		t.Fatal("the condition relative to today stays")
	}
	all := on.Filter[1].Any[1].All
	if len(on.Filter) != 2 || len(on.Filter[1].Any) != 2 || len(all) != 2 || all[0].Op != IsBetween || string(all[0].Value) != `["2023-12-31","2024-01-01"]` {
		t.Fatalf("got %+v", on.Filter)
	}
	if after, err := json.Marshal(view.Filter); err != nil || !slices.Equal(before, after) {
		t.Fatalf("the view itself changed: %s, err=%v", after, err)
	}
}
