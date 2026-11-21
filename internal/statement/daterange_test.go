package statement

import (
	"testing"
	"time"
)

func d(s string) time.Time { t, _ := time.Parse(time.DateOnly, s); return t }

func TestValidateRange(t *testing.T) {
	today := d("2026-11-21")
	tests := []struct {
		name, start, end string
		wantErrField     string
	}{
		{"one day", "2026-11-21", "2026-11-21", ""},
		{"one month", "2026-10-22", "2026-11-21", ""},
		{"exactly 3 years", "2023-11-22", "2026-11-21", ""},
		{"3 years and a day", "2023-11-21", "2026-11-21", "start_date"},
		{"3 years ending in the past", "2020-01-01", "2022-12-31", ""},
		{"over 3 years ending in the past", "2019-12-31", "2022-12-31", "start_date"},
		{"start after end", "2026-10-02", "2026-10-01", "start_date"},
		{"end in the future", "2026-11-01", "2026-11-22", "end_date"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRange(d(tt.start), d(tt.end), today)
			if tt.wantErrField == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			ve, ok := err.(*ValidationError)
			if !ok || ve.Field != tt.wantErrField {
				t.Fatalf("want error on %s, got %v", tt.wantErrField, err)
			}
		})
	}
}

func TestEarliestStart(t *testing.T) {
	for end, want := range map[string]string{
		"2026-11-21": "2023-11-22",
		"2026-12-31": "2024-01-01",
		"2028-02-29": "2025-03-01", // leap day clamps to 28 Feb, then the day after
		"2027-03-01": "2024-03-02",
	} {
		if got := earliestStart(d(end)).Format(time.DateOnly); got != want {
			t.Errorf("earliestStart(%s) = %s, want %s", end, got, want)
		}
	}
}
