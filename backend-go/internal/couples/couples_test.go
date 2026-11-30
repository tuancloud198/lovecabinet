package couples

import (
	"reflect"
	"testing"
	"time"

	"lovecabinet/api/internal/core"
)

func day(s string) *time.Time {
	d, ok := core.ParseDate(s)
	if !ok {
		panic(s)
	}
	return &d.Time
}

func TestValidateDates(t *testing.T) {
	today := core.NewDate(2026, 12, 1)
	for _, tc := range []struct {
		met, since *time.Time
		want       string
	}{
		{nil, nil, ""},
		{day("2023-11-23"), day("2024-02-14"), ""},
		{day("2024-02-14"), day("2024-02-14"), ""}, // same day is fine
		{day("2026-12-01"), nil, ""},               // today is not the future
		{day("2026-12-02"), nil, "Ngày không được ở tương lai."},
		{nil, day("2027-01-01"), "Ngày không được ở tương lai."},
		{day("2027-01-01"), day("2020-01-01"), "Ngày không được ở tương lai."}, // the future is checked first
		{day("2024-02-14"), day("2023-01-01"), "Ngày yêu nhau phải sau ngày gặp nhau."},
	} {
		if got := validateDates(tc.met, tc.since, today); got != tc.want {
			t.Errorf("validateDates(%v, %v) = %q, want %q", tc.met, tc.since, got, tc.want)
		}
	}
}

func TestUTCISO(t *testing.T) {
	hcm := time.FixedZone("ICT", 7*3600)
	if got := UTCISO(time.Date(2026, 11, 30, 22, 15, 3, 120000500, hcm)); got != "2026-11-30T15:15:03.120000+00:00" {
		t.Errorf("got %s", got)
	}
	if got := UTCISO(time.Date(2026, 11, 30, 15, 15, 3, 0, time.UTC)); got != "2026-11-30T15:15:03+00:00" {
		t.Errorf("got %s", got)
	}
	if got := UTCISO(time.Date(2026, 1, 2, 3, 4, 5, 5000, time.UTC)); got != "2026-01-02T03:04:05.000005+00:00" {
		t.Errorf("got %s", got)
	}
}

func TestApplyFormBlanks(t *testing.T) {
	in := map[string]any{"met_on": "", "name": "", "pet_mood": "", "pet_name": "Mochi", "dating_since": "2024-01-01"}
	got := applyFormBlanks(in, []string{"met_on", "dating_since"}, []string{"name", "pet_name"})
	want := map[string]any{"met_on": nil, "pet_mood": "", "pet_name": "Mochi", "dating_since": "2024-01-01"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if in["name"] != "" || in["met_on"] != "" {
		t.Error("the request body must not change")
	}
}
