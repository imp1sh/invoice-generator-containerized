// Recurring invoices: a schedule in an invoice definition makes it
// periodic, and run-due generates an invoice for every interval period
// whose scheduled day has passed and that has not been generated yet.

package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule makes an invoice definition recurring. `invoice run-due`
// picks such definitions up and generates one invoice per interval
// period, dated on the period's scheduled day.
//
// Interval and anchor:
//
//		schedule:
//		  every: month    # day | week | month | quarter | year
//		  on: 1           # day-of-month (month/quarter) or weekday (week)
//		  start: "2026-01-01"  # no invoices before this date
//		  end: "2027-12-31"    # no invoices after this date
//
//	  - every: day — one invoice per calendar day; on is not allowed.
//	  - every: week — on is the weekday (mon..sun or 1..7, default mon);
//	    the period is the ISO week and the invoice is dated on that
//	    weekday.
//	  - every: month / quarter — on is the day of the period's first
//	    month (default 1). A day the month does not have clamps to its
//	    last day, so on: 31 bills on the last day of every month.
//	  - every: year — the month and day come from start (default
//	    1 January); on is not allowed.
//
// start bounds the first invoice; without it, the first period is the
// one containing the earliest already-generated invoice, or — for a
// new definition — the current period. Periods whose scheduled day has
// passed and that have no generated snapshot are due; run-due then
// generates them oldest first, so a cluster outage does not lose a
// billing period.
type Schedule struct {
	Every string `yaml:"every" toml:"every"`
	On    string `yaml:"on,omitempty" toml:"on"`
	Start string `yaml:"start,omitempty" toml:"start"`
	End   string `yaml:"end,omitempty" toml:"end"`
	// ID is the older form of the definition's top-level id:.
	ID string `yaml:"id,omitempty" toml:"id"`
	// Arrears bills the period before the due one: the invoice of
	// 1 December covers November. Without it, an invoice covers the
	// period it is due in.
	Arrears bool `yaml:"arrears,omitempty" toml:"arrears"`
}

// ServiceRange is the service period a recurring invoice for period p
// covers: p itself, or the period before it with arrears.
func (s *Schedule) ServiceRange(p Period) (first, last time.Time) {
	first, last = s.Range(p.Date)
	if s.Arrears {
		first, last = s.Range(first.AddDate(0, 0, -1))
	}
	return first, last
}

// Recurring records the provenance of a generated invoice: which
// recurring definition and which billing period produced it. run-due
// writes it into the resolved snapshot and reads it back to decide
// which periods have been invoiced already.
type Recurring struct {
	Definition string `yaml:"definition" toml:"definition"`
	Period     string `yaml:"period" toml:"period"`
}

// Period is one billing interval of a schedule, identified by its key
// and anchored to its scheduled invoice date.
type Period struct {
	Key  string
	Date time.Time
}

// Validate checks the schedule fields. It must run before any period
// computation, because a schedule that cannot be interpreted must fail
// the run instead of silently skipping an invoice.
func (s *Schedule) Validate() error {
	switch s.Every {
	case "day", "week", "month", "quarter", "year":
	default:
		return fmt.Errorf("schedule.every must be one of day, week, month, quarter, year (got %q)", s.Every)
	}
	switch s.Every {
	case "day", "year":
		if s.On != "" {
			return fmt.Errorf("schedule.on is not supported for every: %s — for year set the month and day via schedule.start, for day leave on empty", s.Every)
		}
	case "week":
		if _, err := s.weekdayOffset(); err != nil {
			return err
		}
	case "month", "quarter":
		if _, err := s.dayOfMonth(); err != nil {
			return err
		}
	}
	start, end, err := s.Bounds()
	if err != nil {
		return err
	}
	if !start.IsZero() && !end.IsZero() && end.Before(start) {
		return fmt.Errorf("schedule.end (%s) is before schedule.start (%s)", s.End, s.Start)
	}
	return nil
}

// bounds parses start and end; both are optional ISO dates.
func (s *Schedule) Bounds() (start, end time.Time, err error) {
	if s.Start != "" {
		if start, err = parseISODate(s.Start, "schedule.start"); err != nil {
			return time.Time{}, time.Time{}, err
		}
	}
	if s.End != "" {
		if end, err = parseISODate(s.End, "schedule.end"); err != nil {
			return time.Time{}, time.Time{}, err
		}
	}
	return start, end, nil
}

func parseISODate(v, what string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", v)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an ISO date (YYYY-MM-DD): %q", what, v)
	}
	return t, nil
}

// dayOfMonth interprets schedule.on as a day of the month (1-31,
// default 1) for the month and quarter intervals.
func (s *Schedule) dayOfMonth() (int, error) {
	if s.On == "" {
		return 1, nil
	}
	d, err := strconv.Atoi(s.On)
	if err != nil || d < 1 || d > 31 {
		return 0, fmt.Errorf("schedule.on must be a day of the month (1-31) for every: %s, got %q", s.Every, s.On)
	}
	return d, nil
}

// weekdayOffset interprets schedule.on as a weekday for the week
// interval: 0 = Monday … 6 = Sunday (default Monday).
func (s *Schedule) weekdayOffset() (int, error) {
	if s.On == "" {
		return 0, nil
	}
	names := map[string]int{
		"mon": 0, "monday": 0, "tue": 1, "tuesday": 1, "wed": 2, "wednesday": 2,
		"thu": 3, "thursday": 3, "fri": 4, "friday": 4, "sat": 5, "saturday": 5,
		"sun": 6, "sunday": 6,
	}
	if off, ok := names[strings.ToLower(s.On)]; ok {
		return off, nil
	}
	if n, err := strconv.Atoi(s.On); err == nil && n >= 1 && n <= 7 {
		return n - 1, nil
	}
	return 0, fmt.Errorf("schedule.on must be a weekday (mon..sun or 1..7) for every: week, got %q", s.On)
}

// PeriodOf returns the period that contains t: its key and the
// scheduled invoice date within that period. The period is computed in
// t's own location, so an anchor and a "now" from different timezones
// still enumerate the same periods.
func (s *Schedule) PeriodOf(t time.Time) Period {
	switch s.Every {
	case "day":
		date := midnight(t)
		return Period{Key: date.Format("2006-01-02"), Date: date}
	case "week":
		mon := midnight(t).AddDate(0, 0, -weekdayOffsetFromSunday(t.Weekday()))
		y, w := mon.ISOWeek()
		off, _ := s.weekdayOffset() // validated by Validate
		return Period{
			Key:  fmt.Sprintf("%04d-W%02d", y, w),
			Date: mon.AddDate(0, 0, off),
		}
	case "month":
		return Period{
			Key:  fmt.Sprintf("%04d-%02d", t.Year(), int(t.Month())),
			Date: scheduledDay(t.Location(), t.Year(), t.Month(), s),
		}
	case "quarter":
		q := (int(t.Month())-1)/3 + 1
		firstMonth := time.Month((q-1)*3 + 1)
		return Period{
			Key:  fmt.Sprintf("%04d-Q%d", t.Year(), q),
			Date: scheduledDay(t.Location(), t.Year(), firstMonth, s),
		}
	default: // year: month and day come from start (default 1 January)
		m, d := time.January, 1
		if start, _, err := s.Bounds(); err == nil && !start.IsZero() {
			m, d = start.Month(), start.Day()
		}
		return Period{
			Key:  fmt.Sprintf("%04d", t.Year()),
			Date: time.Date(t.Year(), m, d, 0, 0, 0, 0, t.Location()),
		}
	}
}

// nextAfter returns a time inside the period after the one containing
// t, so PeriodOf(nextAfter(t)) enumerates the following period.
func (s *Schedule) nextAfter(t time.Time) time.Time {
	switch s.Every {
	case "day":
		return midnight(t).AddDate(0, 0, 1)
	case "week":
		return midnight(t).AddDate(0, 0, 7)
	case "month":
		return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
	case "quarter":
		q := (int(t.Month())-1)/3 + 1
		return time.Date(t.Year(), time.Month((q-1)*3+1)+3, 1, 0, 0, 0, 0, t.Location())
	default:
		return time.Date(t.Year()+1, time.January, 1, 0, 0, 0, 0, t.Location())
	}
}

// DuePeriods returns every period of the schedule that has not been
// generated yet (per generated, keyed by period) and whose scheduled
// day has already passed, oldest first. anchor bounds the enumeration
// at the past; it is the schedule's start date, the earliest already
// generated period, or now for a fresh definition. now decides what is
// due: a period is due when its scheduled date is not in the future.
// The end date, when set, drops every period after it.
func (s *Schedule) DuePeriods(anchor, now time.Time, generated map[string]bool) []Period {
	start, end, _ := s.Bounds()
	var due []Period
	cur := anchor
	current := s.PeriodOf(now)
	currentDay := current.Date.Format("2006-01-02")
	// An anchor after the current period (a start date in the future)
	// yields nothing. Days are compared as ISO strings, like
	// appendIfDue does, so the anchor's and now's time zones cannot
	// shift a period. The bound is a last guard against a schedule that
	// never reaches the current period.
	for i := 0; i < maxPeriods; i++ {
		p := s.PeriodOf(cur)
		if p.Key != current.Key && p.Date.Format("2006-01-02") > currentDay {
			break
		}
		appendIfDue(&due, p, now, start, end, generated)
		if p.Key == current.Key {
			break
		}
		cur = s.nextAfter(cur)
	}
	return due
}

// maxPeriods bounds one enumeration: more than a century of daily
// periods.
const maxPeriods = 40000

// Range returns the first and the last day of the period that contains
// t: the service period a recurring invoice covers.
func (s *Schedule) Range(t time.Time) (first, last time.Time) {
	switch s.Every {
	case "day":
		first = midnight(t)
		return first, first
	case "week":
		first = midnight(t).AddDate(0, 0, -weekdayOffsetFromSunday(t.Weekday()))
		return first, first.AddDate(0, 0, 6)
	case "month":
		first = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
		return first, first.AddDate(0, 1, -1)
	case "quarter":
		q := (int(t.Month())-1)/3 + 1
		first = time.Date(t.Year(), time.Month((q-1)*3+1), 1, 0, 0, 0, 0, t.Location())
		return first, first.AddDate(0, 3, -1)
	default: // year: from the anniversary (start's month and day) for one year
		first = s.PeriodOf(t).Date
		if t.Format("2006-01-02") < first.Format("2006-01-02") {
			first = first.AddDate(-1, 0, 0) // before this year's anniversary
		}
		return first, first.AddDate(1, 0, -1)
	}
}

func appendIfDue(due *[]Period, p Period, now, start, end time.Time, generated map[string]bool) {
	// All bounds are calendar dates, compared as zero-padded ISO strings:
	// comparing instants would mix timezones (a UTC-parsed schedule.start
	// against a local period date can shift a period by a day).
	pDay := p.Date.Format("2006-01-02")
	if pDay > now.Format("2006-01-02") {
		return // scheduled day has not passed yet
	}
	if !start.IsZero() && pDay < start.Format("2006-01-02") {
		return
	}
	if !end.IsZero() && pDay > end.Format("2006-01-02") {
		return
	}
	if generated[p.Key] {
		return
	}
	*due = append(*due, p)
}

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// weekdayOffsetFromSunday converts Go's Sunday-based weekday into the
// number of days since Monday.
func weekdayOffsetFromSunday(w time.Weekday) int {
	return (int(w) + 6) % 7
}

// scheduledDay builds the scheduled date of a month/quarter period,
// clamping schedule.on to the month's last day.
func scheduledDay(loc *time.Location, year int, month time.Month, s *Schedule) time.Time {
	d, _ := s.dayOfMonth() // validated by Validate
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, loc).Day()
	if d > last {
		d = last
	}
	return time.Date(year, month, d, 0, 0, 0, 0, loc)
}
