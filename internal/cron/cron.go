// Package cron implements a small 5-field cron schedule parser (minute hour
// day-of-month month day-of-week). It supports lists, ranges and steps and
// evaluates schedules in the location of the times passed to Next/Match.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed cron expression. The zero value matches nothing.
type Schedule struct {
	minute uint64
	hour   uint64
	dom    uint64
	month  uint64
	dow    uint64
	domAny bool
	dowAny bool
}

type fieldSpec struct {
	name string
	min  int
	max  int
}

var specs = [5]fieldSpec{
	{"minute", 0, 59},
	{"hour", 0, 23},
	{"day-of-month", 1, 31},
	{"month", 1, 12},
	{"day-of-week", 0, 7},
}

var fieldNames = []string{"minute", "hour", "day-of-month", "month", "day-of-week"}

// Parse parses a standard 5-field cron expression.
func Parse(expr string) (Schedule, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return Schedule{}, fmt.Errorf("cron: expected 5 fields, got %d", len(fields))
	}
	var s Schedule
	bits := [5]*uint64{&s.minute, &s.hour, &s.dom, &s.month, &s.dow}
	for i, raw := range fields {
		if err := parseField(raw, specs[i], bits[i]); err != nil {
			return Schedule{}, fmt.Errorf("cron: %s: %w", fieldNames[i], err)
		}
	}
	// Sunday may be written as 7.
	if s.dow&(1<<7) != 0 {
		s.dow |= 1 << 0
		s.dow &^= 1 << 7
	}
	s.domAny = fields[2] == "*"
	s.dowAny = fields[4] == "*"
	if s.minute == 0 || s.hour == 0 || s.dom == 0 || s.month == 0 || s.dow == 0 {
		return Schedule{}, fmt.Errorf("cron: expression matches nothing")
	}
	return s, nil
}

func parseField(raw string, spec fieldSpec, dst *uint64) error {
	if raw == "" {
		return fmt.Errorf("empty field")
	}
	for _, part := range strings.Split(raw, ",") {
		if part == "" {
			return fmt.Errorf("empty list item")
		}
		rangePart, step := part, 1
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			n, err := strconv.Atoi(part[idx+1:])
			if err != nil || n <= 0 {
				return fmt.Errorf("invalid step %q", part[idx+1:])
			}
			step = n
		}
		var lo, hi int
		switch {
		case rangePart == "*":
			lo, hi = spec.min, spec.max
		case strings.Contains(rangePart, "-"):
			bounds := strings.SplitN(rangePart, "-", 2)
			a, errA := strconv.Atoi(bounds[0])
			b, errB := strconv.Atoi(bounds[1])
			if errA != nil || errB != nil {
				return fmt.Errorf("invalid range %q", rangePart)
			}
			lo, hi = a, b
		default:
			v, err := strconv.Atoi(rangePart)
			if err != nil {
				return fmt.Errorf("invalid value %q", rangePart)
			}
			lo, hi = v, v
			if step > 1 {
				hi = spec.max
			}
		}
		if lo < spec.min || hi > spec.max || lo > hi {
			return fmt.Errorf("value %q out of range [%d,%d]", rangePart, spec.min, spec.max)
		}
		for v := lo; v <= hi; v += step {
			*dst |= 1 << uint(v)
		}
	}
	return nil
}

func has(mask uint64, v int) bool {
	return mask&(1<<uint(v)) != 0
}

func (s Schedule) dayMatches(t time.Time) bool {
	domOK := has(s.dom, t.Day())
	dowOK := has(s.dow, int(t.Weekday()))
	switch {
	case s.domAny && s.dowAny:
		return true
	case s.domAny:
		return dowOK
	case s.dowAny:
		return domOK
	default:
		// Standard cron semantics: when both are restricted, either match wins.
		return domOK || dowOK
	}
}

// Match reports whether t (truncated to the minute) satisfies the schedule.
func (s Schedule) Match(t time.Time) bool {
	if s.minute == 0 || s.hour == 0 || s.dom == 0 || s.month == 0 || s.dow == 0 {
		return false
	}
	return has(s.minute, t.Minute()) &&
		has(s.hour, t.Hour()) &&
		has(s.month, int(t.Month())) &&
		s.dayMatches(t)
}

// Next returns the first matching minute strictly after after. It returns the
// zero time when no match exists within five years.
func (s Schedule) Next(after time.Time) time.Time {
	if s.minute == 0 || s.hour == 0 || s.dom == 0 || s.month == 0 || s.dow == 0 {
		return time.Time{}
	}
	loc := after.Location()
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.AddDate(5, 0, 0)
	for !t.After(limit) {
		if !has(s.month, int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !has(s.hour, t.Hour()) {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !has(s.minute, t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}
