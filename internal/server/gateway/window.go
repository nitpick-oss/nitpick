package gateway

import (
	"fmt"
	"time"
)

// Window is how long a budget counts spend before it starts again from zero.
type Window string

// The windows an administrator may choose. All are calendar windows in UTC, so every
// person and every server agrees where one ends. A rolling window is a later option.
const (
	WindowHour  Window = "hour"
	WindowDay   Window = "day"
	WindowWeek  Window = "week"
	WindowMonth Window = "month"
)

// Windows lists the windows in the order the hub shows them.
func Windows() []Window { return []Window{WindowHour, WindowDay, WindowWeek, WindowMonth} }

// ValidWindow reports whether w is one the gateway knows.
func ValidWindow(w Window) bool {
	for _, v := range Windows() {
		if v == w {
			return true
		}
	}
	return false
}

// Bounds returns the start of the window that holds t and the start of the next one. A week
// begins on Monday, as ISO 8601 has it.
func (w Window) Bounds(t time.Time) (start, end time.Time, err error) {
	t = t.UTC()
	switch w {
	case WindowHour:
		start = t.Truncate(time.Hour)
		end = start.Add(time.Hour)
	case WindowDay:
		start = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		end = start.AddDate(0, 0, 1)
	case WindowWeek:
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		back := (int(day.Weekday()) + 6) % 7
		start = day.AddDate(0, 0, -back)
		end = start.AddDate(0, 0, 7)
	case WindowMonth:
		start = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		end = start.AddDate(0, 1, 0)
	default:
		return time.Time{}, time.Time{}, fmt.Errorf("unknown window %q", string(w))
	}
	return start, end, nil
}
