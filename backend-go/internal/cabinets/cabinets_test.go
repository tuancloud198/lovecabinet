package cabinets

import "testing"

func TestResolveYear(t *testing.T) {
	y := int64(2025)
	if got := resolveYear(&y, true, false); got == nil || *got != 2025 {
		t.Errorf("given year: %v", got)
	}
	if got := resolveYear(nil, false, false); got == nil || *got != DefaultYear {
		t.Errorf("create / PUT without a year takes the default: %v", got)
	}
	if got := resolveYear(nil, false, true); got != nil {
		t.Errorf("PATCH without a year keeps the current one: %v", *got)
	}
}
