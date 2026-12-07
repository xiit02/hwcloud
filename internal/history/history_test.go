package history

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRecordAndTrend7Days(t *testing.T) {
	tmp := t.TempDir()
	pathOverride = filepath.Join(tmp, "points_history.json")
	t.Cleanup(func() { pathOverride = "" })

	// Seed yesterday and today
	mu.Lock()
	l := loadLocked()
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	l.Accounts["acc1"] = map[string]int{yesterday: 1300}
	saveLocked(l)
	mu.Unlock()

	Record("acc1", 1330)
	series, delta := Trend7Days("acc1", map[string]int{"acc1": 1330})
	if len(series) != 7 {
		t.Fatalf("expected 7 points, got %d", len(series))
	}
	if delta != 30 {
		t.Fatalf("expected today delta 30, got %d", delta)
	}
	if series[6].Points != 1330 {
		t.Fatalf("expected latest points 1330, got %d", series[6].Points)
	}
}

func TestRecordFirstDayBaselineDelta(t *testing.T) {
	tmp := t.TempDir()
	pathOverride = filepath.Join(tmp, "points_history.json")
	t.Cleanup(func() { pathOverride = "" })

	// Day 1 with no yesterday snapshot: starts at 1440, then tasks push it to 1820.
	Record("acc1", 1440)
	Record("acc1", 1820)

	series, delta := Trend7Days("acc1", map[string]int{"acc1": 1820})
	if len(series) != 7 {
		t.Fatalf("expected 7 points, got %d", len(series))
	}
	if delta != 380 {
		t.Fatalf("expected Day 1 today delta 380, got %d (series[5]=%d, series[6]=%d)", delta, series[5].Points, series[6].Points)
	}
	if series[6].Points != 1820 {
		t.Fatalf("expected latest points 1820, got %d", series[6].Points)
	}
}
