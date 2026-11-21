package statement

import "time"

// maxRangeYears caps how long a single statement's date range may be.
const maxRangeYears = 3

// validateRange checks an inclusive date range: start on or before end, end
// not in the future, and no longer than three years. All dates are UTC
// calendar dates.
func validateRange(start, end, today time.Time) error {
	if end.After(today) {
		return &ValidationError{Field: "end_date", Message: "must not be in the future"}
	}
	if start.After(end) {
		return &ValidationError{Field: "start_date", Message: "must be on or before end_date"}
	}
	if start.Before(earliestStart(end)) {
		return &ValidationError{Field: "start_date", Message: "date range must not be longer than 3 years"}
	}
	return nil
}

// earliestStart is the first day of a three-year window ending on end
// (inclusive). The day is clamped to the month's length, so a window ending
// on 2028-02-29 starts on 2025-03-01.
func earliestStart(end time.Time) time.Time {
	y, m, d := end.Date()
	first := time.Date(y-maxRangeYears, m, 1, 0, 0, 0, 0, time.UTC)
	if last := first.AddDate(0, 1, -1).Day(); d > last {
		d = last
	}
	return time.Date(first.Year(), first.Month(), d, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
}

func dateOnly(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
