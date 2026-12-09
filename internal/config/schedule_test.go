package config

import (
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func mustSchedule(t *testing.T, src string) *Schedule {
	t.Helper()
	var cfg Config
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Schedule == nil {
		t.Fatal("no schedule in config")
	}
	if err := cfg.Schedule.Validate(); err != nil {
		t.Fatal(err)
	}
	return cfg.Schedule
}

func date(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSchedulePeriodOfMonth(t *testing.T) {
	s := mustSchedule(t, "schedule:\n  every: month\n  on: 1\n")
	p := s.PeriodOf(date(t, "2026-03-15"))
	if p.Key != "2026-03" || p.Date.Format("2006-01-02") != "2026-03-01" {
		t.Errorf("period = %s %s", p.Key, p.Date)
	}
	// Day clamping: 31 clamps to the shorter months' last day.
	s31 := mustSchedule(t, "schedule:\n  every: month\n  on: 31\n")
	if got := s31.PeriodOf(date(t, "2026-02-15")).Date.Format("2006-01-02"); got != "2026-02-28" {
		t.Errorf("clamped day = %s, want 2026-02-28", got)
	}
	if got := s31.PeriodOf(date(t, "2024-02-15")).Date.Format("2006-01-02"); got != "2024-02-29" {
		t.Errorf("leap year day = %s, want 2024-02-29", got)
	}
}

func TestSchedulePeriodOfWeek(t *testing.T) {
	s := mustSchedule(t, "schedule:\n  every: week\n  on: friday\n")
	// 2026-03-11 is a Wednesday in ISO week 11; Friday is 2026-03-13.
	p := s.PeriodOf(date(t, "2026-03-11"))
	if p.Key != "2026-W11" || p.Date.Format("2006-01-02") != "2026-03-13" {
		t.Errorf("period = %s %s", p.Key, p.Date)
	}
}

func TestSchedulePeriodOfQuarterAndYear(t *testing.T) {
	q := mustSchedule(t, "schedule:\n  every: quarter\n  on: 15\n")
	p := q.PeriodOf(date(t, "2026-05-20"))
	if p.Key != "2026-Q2" || p.Date.Format("2006-01-02") != "2026-04-15" {
		t.Errorf("quarter period = %s %s", p.Key, p.Date)
	}
	y := mustSchedule(t, "schedule:\n  every: year\n  start: \"2026-07-15\"\n")
	p = y.PeriodOf(date(t, "2026-02-01"))
	if p.Key != "2026" || p.Date.Format("2006-01-02") != "2026-07-15" {
		t.Errorf("year period = %s %s", p.Key, p.Date)
	}
	// Default: 1 January.
	yDefault := mustSchedule(t, "schedule:\n  every: year\n")
	if got := yDefault.PeriodOf(date(t, "2026-02-01")).Date.Format("2006-01-02"); got != "2026-01-01" {
		t.Errorf("year default = %s, want 2026-01-01", got)
	}
}

func TestScheduleDuePeriodsCatchUp(t *testing.T) {
	s := mustSchedule(t, "schedule:\n  every: month\n  on: 1\n  start: \"2026-01-01\"\n")
	now := date(t, "2026-03-05") // March has started; Jan+Feb+Mar are due
	due := s.DuePeriods(date(t, "2026-01-01"), now, nil)
	if len(due) != 3 {
		t.Fatalf("due periods = %d, want 3: %+v", len(due), due)
	}
	wantKeys := []string{"2026-01", "2026-02", "2026-03"}
	for i, k := range wantKeys {
		if due[i].Key != k {
			t.Errorf("due[%d].Key = %s, want %s", i, due[i].Key, k)
		}
	}
	if due[0].Date.Format("2006-01-02") != "2026-01-01" {
		t.Errorf("first due date = %s", due[0].Date)
	}

	// Already generated periods are skipped: only March remains.
	generated := map[string]bool{"2026-01": true, "2026-02": true}
	due = s.DuePeriods(date(t, "2026-01-01"), now, generated)
	if len(due) != 1 || due[0].Key != "2026-03" {
		t.Errorf("due = %+v, want only 2026-03", due)
	}
}

func TestScheduleDuePeriodsFutureDayNotDue(t *testing.T) {
	s := mustSchedule(t, "schedule:\n  every: month\n  on: 15\n")
	// Today is the 10th: the period's scheduled day (15th) has not
	// passed — nothing is due even though the definition is due "this
	// month" once the 15th arrives.
	due := s.DuePeriods(date(t, "2026-03-10"), date(t, "2026-03-10"), nil)
	if len(due) != 0 {
		t.Errorf("due = %+v, want none before the scheduled day", due)
	}
	// On the 15th it becomes due.
	due = s.DuePeriods(date(t, "2026-03-15"), date(t, "2026-03-15"), nil)
	if len(due) != 1 || due[0].Key != "2026-03" {
		t.Errorf("due = %+v, want 2026-03 on its scheduled day", due)
	}
}

func TestScheduleDuePeriodsEndBound(t *testing.T) {
	s := mustSchedule(t, "schedule:\n  every: month\n  on: 1\n  start: \"2026-01-01\"\n  end: \"2026-02-01\"\n")
	due := s.DuePeriods(date(t, "2026-01-01"), date(t, "2026-06-05"), nil)
	if len(due) != 2 { // Jan and Feb; March+ are past the end
		t.Errorf("due = %+v, want 2 (bounded by end)", due)
	}
}

func TestScheduleDuePeriodsFreshDefinition(t *testing.T) {
	// No start, no archive: only the current period is due — a new
	// definition must not back-fill the whole year.
	s := mustSchedule(t, "schedule:\n  every: month\n  on: 1\n")
	now := date(t, "2026-06-05")
	due := s.DuePeriods(now, now, nil)
	if len(due) != 1 || due[0].Key != "2026-06" {
		t.Errorf("due = %+v, want only the current period 2026-06", due)
	}
}

func TestScheduleValidateErrors(t *testing.T) {
	cases := []struct {
		src, wantErr string
	}{
		{"schedule:\n  every: fortnight\n", "schedule.every must be one of"},
		{"schedule:\n  every: day\n  on: 5\n", "schedule.on is not supported"},
		{"schedule:\n  every: year\n  on: 15\n", "schedule.on is not supported"},
		{"schedule:\n  every: week\n  on: someday\n", "schedule.on must be a weekday"},
		{"schedule:\n  every: month\n  on: 32\n", "schedule.on must be a day"},
		{"schedule:\n  every: month\n  on: 5\n  start: \"not-a-date\"\n", "schedule.start must be an ISO date"},
		{"schedule:\n  every: month\n  start: \"2026-05-01\"\n  end: \"2026-01-01\"\n", "before schedule.start"},
	}
	for _, tc := range cases {
		var cfg Config
		if err := yaml.Unmarshal([]byte(tc.src), &cfg); err != nil {
			t.Fatal(err)
		}
		err := cfg.Schedule.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("Validate(%s) = %v, want %q", tc.src, err, tc.wantErr)
		}
	}
}

func TestScheduleWeekdayForms(t *testing.T) {
	for _, on := range []string{"", "1", "mon", "Monday", "monday", "MON"} {
		var cfg Config
		if err := yaml.Unmarshal([]byte("schedule:\n  every: week\n  on: \""+on+"\"\n"), &cfg); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Schedule.Validate(); err != nil {
			t.Errorf("on %q: %v", on, err)
		}
		if got := cfg.Schedule.PeriodOf(date(t, "2026-03-11")).Date.Format("2006-01-02"); got != "2026-03-09" {
			t.Errorf("on %q: default/monday date = %s, want 2026-03-09", on, got)
		}
	}
	// Sunday in numbers: 7.
	var cfg Config
	if err := yaml.Unmarshal([]byte("schedule:\n  every: week\n  on: 7\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Schedule.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Schedule.PeriodOf(date(t, "2026-03-11")).Date.Format("2006-01-02"); got != "2026-03-15" {
		t.Errorf("on 7 (sunday) date = %s, want 2026-03-15", got)
	}
}

// A recurring invoice covers its period, or with arrears the period
// before; a yearly period runs from the anniversary for one year.
func TestScheduleServiceRange(t *testing.T) {
	day := func(s string) time.Time {
		d, err := time.Parse("2006-01-02", s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	cases := []struct {
		s           Schedule
		date        string
		first, last string
	}{
		{Schedule{Every: "month"}, "2026-12-01", "2026-12-01", "2026-12-31"},
		{Schedule{Every: "month", Arrears: true}, "2026-12-01", "2026-11-01", "2026-11-30"},
		{Schedule{Every: "quarter", Arrears: true}, "2027-01-01", "2026-10-01", "2026-12-31"},
		{Schedule{Every: "week"}, "2026-12-07", "2026-12-07", "2026-12-13"},
		{Schedule{Every: "day", Arrears: true}, "2026-12-09", "2026-12-08", "2026-12-08"},
		{Schedule{Every: "year", Start: "2025-03-15"}, "2026-03-15", "2026-03-15", "2027-03-14"},
		{Schedule{Every: "year", Start: "2025-03-15", Arrears: true}, "2026-03-15", "2025-03-15", "2026-03-14"},
	}
	for _, c := range cases {
		p := c.s.PeriodOf(day(c.date))
		first, last := c.s.ServiceRange(p)
		if got := first.Format("2006-01-02") + ".." + last.Format("2006-01-02"); got != c.first+".."+c.last {
			t.Errorf("%+v at %s: %s, want %s..%s", c.s, c.date, got, c.first, c.last)
		}
	}
}
