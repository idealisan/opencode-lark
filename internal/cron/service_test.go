package cron

import (
	"testing"
	"time"
)

func TestParseScheduleInterval(t *testing.T) {
	tests := []struct {
		expr string
		want time.Duration
	}{
		{"every 5m", 5 * time.Minute},
		{"every 1h", time.Hour},
		{"EVERY 2H", 2 * time.Hour},
		{"  every  10  m  ", 10 * time.Minute},
	}
	for _, tt := range tests {
		got, err := parseSchedule(tt.expr)
		if err != nil {
			t.Errorf("parseSchedule(%q) returned error: %v", tt.expr, err)
			continue
		}
		if got.kind != scheduleInterval {
			t.Errorf("parseSchedule(%q): kind = %q, want %q", tt.expr, got.kind, scheduleInterval)
		}
		if got.interval != tt.want {
			t.Errorf("parseSchedule(%q): interval = %v, want %v", tt.expr, got.interval, tt.want)
		}
	}
}

func TestParseScheduleDaily(t *testing.T) {
	tests := []struct {
		expr         string
		hour, minute int
	}{
		{"daily 09:30", 9, 30},
		{"DAILY 7:05", 7, 5},
		{"daily 23:59", 23, 59},
		{"daily 0:00", 0, 0},
	}
	for _, tt := range tests {
		got, err := parseSchedule(tt.expr)
		if err != nil {
			t.Errorf("parseSchedule(%q) returned error: %v", tt.expr, err)
			continue
		}
		if got.kind != scheduleDaily {
			t.Errorf("parseSchedule(%q): kind = %q, want %q", tt.expr, got.kind, scheduleDaily)
		}
		if got.hour != tt.hour || got.minute != tt.minute {
			t.Errorf("parseSchedule(%q): time = %02d:%02d, want %02d:%02d",
				tt.expr, got.hour, got.minute, tt.hour, tt.minute)
		}
	}
}

func TestParseScheduleInvalid(t *testing.T) {
	exprs := []string{
		"", "   ", "every 0m", "every 0h", "every 5s", "every 5", "every m",
		"every -1m", "daily 24:00", "daily 12:60", "daily 9:3", "daily -1:00",
		"daily", "* * * * *", "every 999999999999999999999h",
	}
	for _, expr := range exprs {
		if _, err := parseSchedule(expr); err == nil {
			t.Errorf("parseSchedule(%q) should return an error", expr)
		}
	}
}

func TestScheduleDelay(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 30, 0, 0, time.UTC)

	interval := parsedSchedule{kind: scheduleInterval, interval: 5 * time.Minute}
	if got := interval.delay(now); got != 5*time.Minute {
		t.Errorf("interval delay = %v, want %v", got, 5*time.Minute)
	}

	tests := []struct {
		name         string
		hour, minute int
		want         time.Duration
	}{
		{"later today", 10, 31, time.Minute},
		{"exactly now rolls to tomorrow", 10, 30, 24 * time.Hour},
		{"earlier today rolls to tomorrow", 9, 0, 22*time.Hour + 30*time.Minute},
	}
	for _, tt := range tests {
		sched := parsedSchedule{kind: scheduleDaily, hour: tt.hour, minute: tt.minute}
		if got := sched.delay(now); got != tt.want {
			t.Errorf("%s: delay = %v, want %v", tt.name, got, tt.want)
		}
	}
}
