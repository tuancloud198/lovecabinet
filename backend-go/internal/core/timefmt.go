package core

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Date is a calendar date (Django DateField), shown as "YYYY-MM-DD".
type Date struct {
	time.Time // midnight UTC of that day
}

func DateOf(t time.Time) Date {
	y, m, d := t.Date()
	return Date{time.Date(y, m, d, 0, 0, 0, 0, time.UTC)}
}

func NewDate(y int, m time.Month, d int) Date { return Date{time.Date(y, m, d, 0, 0, 0, 0, time.UTC)} }

func (d Date) String() string { return d.Format("2006-01-02") }

func (d Date) AddDays(n int) Date { return Date{d.Time.AddDate(0, 0, n)} }

// ParseDate accepts what DRF's DateField does for our clients: "YYYY-MM-DD".
// ParseDate reads a date like Django's parse_date: "2026-01-05", "20260105" or "2026-1-5".
func ParseDate(s string) (Date, bool) {
	for _, layout := range []string{"2006-01-02", "20060102"} {
		if t, err := time.Parse(layout, s); err == nil {
			return Date{t}, true
		}
	}
	m := looseDate.FindStringSubmatch(s)
	if m == nil {
		return Date{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	if y < 1 || mo < 1 || mo > 12 {
		return Date{}, false
	}
	return Exact(y, time.Month(mo), d)
}

var looseDate = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})$`)

// Exact is the date (y, m, d), or false when it doesn't exist (31/02, 29/02 outside leap years).
func Exact(y int, m time.Month, d int) (Date, bool) {
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	if t.Day() != d || t.Month() != m {
		return Date{}, false
	}
	return Date{t}, true
}

// DateOrNil is the JSON value of an optional date: "YYYY-MM-DD" or null.
func DateOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return DateOf(*t).String()
}

// DateTime formats a timestamp like DRF's DateTimeField with USE_TZ and TIME_ZONE = Asia/Ho_Chi_Minh:
// Python's isoformat() in local time, e.g. "2026-11-30T22:15:03.120000+07:00" (6 fraction digits, or none
// when the microseconds are 0; "Z" if the offset were +00:00).
func (c Config) DateTime(t time.Time) string {
	t = t.In(c.Location)
	us := t.Nanosecond() / 1000
	base := t.Format("2006-01-02T15:04:05")
	if us != 0 {
		base += fmt.Sprintf(".%06d", us)
	}
	_, offset := t.Zone()
	if offset == 0 {
		return base + "Z"
	}
	sign := '+'
	if offset < 0 {
		sign = '-'
		offset = -offset
	}
	return fmt.Sprintf("%s%c%02d:%02d", base, sign, offset/3600, (offset%3600)/60)
}

// DateTimeOrNil formats an optional timestamp (null when nil).
func (c Config) DateTimeOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return c.DateTime(*t)
}

// LocalDate is the local calendar day of a timestamp (Django's timezone.localdate(value)).
func (c Config) LocalDate(t time.Time) Date { return DateOf(t.In(c.Location)) }
