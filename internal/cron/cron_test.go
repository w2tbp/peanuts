package cron

import (
	"testing"
	"time"
)

func TestParseAndMatch(t *testing.T) {
	s, err := Parse("0 4 * * *")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	at := time.Date(2026, 6, 1, 4, 0, 0, 0, time.UTC)
	if !s.Match(at) {
		t.Errorf("04:00 should match")
	}
	if s.Match(at.Add(time.Minute)) || s.Match(at.Add(-time.Hour)) {
		t.Errorf("non-matching times accepted")
	}

	// Lists, ranges, steps and Sunday as 7.
	s, err = Parse("*/15 9-17 * * 1-5")
	if err != nil {
		t.Fatalf("Parse ranges: %v", err)
	}
	mon := time.Date(2026, 6, 1, 9, 45, 0, 0, time.UTC) // Monday
	if !s.Match(mon) {
		t.Errorf("09:45 Monday should match")
	}
	if s.Match(time.Date(2026, 6, 1, 9, 46, 0, 0, time.UTC)) {
		t.Errorf("09:46 should not match")
	}
	sat := time.Date(2026, 6, 6, 10, 0, 0, 0, time.UTC)
	if s.Match(sat) {
		t.Errorf("Saturday should not match 1-5")
	}

	s, err = Parse("0 0 * * 7")
	if err != nil {
		t.Fatalf("Parse sunday=7: %v", err)
	}
	if !s.Match(time.Date(2026, 6, 7, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("Sunday should match 7")
	}

	// Day-of-month and day-of-week both restricted: either may match.
	s, err = Parse("0 8 1 * 1")
	if err != nil {
		t.Fatalf("Parse dom+dow: %v", err)
	}
	first := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC) // Monday the 1st
	if !s.Match(first) {
		t.Errorf("first Monday should match")
	}
	monday := time.Date(2026, 6, 8, 8, 0, 0, 0, time.UTC)
	if !s.Match(monday) {
		t.Errorf("other Monday should match")
	}
	if !s.Match(time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("first of month should match")
	}
}

func TestParseRejectsInvalid(t *testing.T) {
	for _, expr := range []string{
		"", "0 4 * *", "0 4 * * * *",
		"60 4 * * *", "0 24 * * *", "0 4 0 * *", "0 4 * 13 *", "0 4 * * 8",
		"*/0 4 * * *", "a 4 * * *", "5-1 4 * * *", "1,,2 4 * * *",
	} {
		if _, err := Parse(expr); err == nil {
			t.Errorf("Parse(%q) succeeded, want error", expr)
		}
	}
}

func TestNext(t *testing.T) {
	s, err := Parse("0 4 * * *")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	after := time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)
	got := s.Next(after)
	want := time.Date(2026, 6, 2, 4, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Next = %v, want %v", got, want)
	}
	// Strictly after: at an exact match it moves to the next occurrence.
	got = s.Next(time.Date(2026, 6, 1, 4, 0, 0, 0, time.UTC))
	if !got.Equal(want) {
		t.Errorf("Next exact = %v, want %v", got, want)
	}

	// Month rollover and weekday filtering.
	s, _ = Parse("30 9 * * 1")
	after = time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC) // Wednesday
	got = s.Next(after)
	want = time.Date(2026, 6, 8, 9, 30, 0, 0, time.UTC) // Monday
	if !got.Equal(want) {
		t.Errorf("Next weekday = %v, want %v", got, want)
	}

	// Impossible date (Feb 31) returns zero rather than looping.
	s, err = Parse("0 0 31 2 *")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := s.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !got.IsZero() {
		t.Errorf("impossible schedule Next = %v, want zero", got)
	}
}
