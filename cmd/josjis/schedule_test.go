package main

import (
	"testing"
	"time"
)

func TestParseClock(t *testing.T) {
	for in, ok := range map[string]bool{"03:00": true, "23:59": true, "00:00": true, "3:00": false, "24:00": false, "12:60": false, "ab:cd": false, "": false, "03:00:00": false, "03-00": false} {
		_, _, err := parseClock(in)
		if (err == nil) != ok {
			t.Errorf("%q: err=%v", in, err)
		}
	}
}

func TestNextRunIsAlwaysInTheFutureAndWithinADay(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct{ h, m int }{{3, 0}, {10, 0}, {10, 1}, {23, 59}, {0, 0}} {
		n := nextRun(now, c.h, c.m)
		if !n.After(now) || n.Sub(now) > 24*time.Hour {
			t.Errorf("%d:%d -> %v", c.h, c.m, n)
		}
		if n.Hour() != c.h || n.Minute() != c.m {
			t.Errorf("%d:%d -> %v", c.h, c.m, n)
		}
	}
}
