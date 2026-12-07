package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"cloudgrow/internal/config"
	"cloudgrow/internal/fsutil"
)

// DayPoint represents one daily point entry on the 7-day trend chart.
type DayPoint struct {
	Date   string `json:"date"`
	Label  string `json:"label"`
	Points int    `json:"points"`
	Delta  int    `json:"delta"`
}

type ledgerFile struct {
	// Accounts maps accountID -> date (YYYY-MM-DD) -> latest total points.
	Accounts map[string]map[string]int `json:"accounts"`
	// DayStart maps accountID -> date (YYYY-MM-DD) -> earliest recorded points on that date.
	// Used as baseline on Day 1 (before any prior day exists) so today's delta reflects real gain.
	DayStart map[string]map[string]int `json:"day_start,omitempty"`
}

var (
	mu sync.Mutex
	// pathOverride is only for isolated unit tests.
	pathOverride string
)

func ledgerPath() string {
	if pathOverride != "" {
		return pathOverride
	}
	return filepath.Join(config.Root(), "state", "points_history.json")
}

func loadLocked() ledgerFile {
	out := ledgerFile{
		Accounts: map[string]map[string]int{},
		DayStart: map[string]map[string]int{},
	}
	raw, err := os.ReadFile(ledgerPath())
	if err != nil {
		return out
	}
	var loaded ledgerFile
	if json.Unmarshal(raw, &loaded) == nil {
		for k, v := range loaded.Accounts {
			if v != nil {
				out.Accounts[k] = v
			}
		}
		for k, v := range loaded.DayStart {
			if v != nil {
				out.DayStart[k] = v
			}
		}
	}
	return out
}

func saveLocked(l ledgerFile) {
	// Keep at most 90 most recent days per account so the file never bloats.
	cutoff := time.Now().AddDate(0, 0, -90).Format("2006-01-02")
	for _, m := range l.Accounts {
		for d := range m {
			if d < cutoff {
				delete(m, d)
			}
		}
	}
	for _, m := range l.DayStart {
		for d := range m {
			if d < cutoff {
				delete(m, d)
			}
		}
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return
	}
	_ = fsutil.WriteFileAtomic(ledgerPath(), b, 0o600)
}

// Record persists today's latest points snapshot for an account,
// preserving the earliest observed value of the day as today's baseline.
func Record(accountID string, points int) {
	if accountID == "" || points < 0 {
		return
	}
	today := time.Now().Format("2006-01-02")

	mu.Lock()
	defer mu.Unlock()
	l := loadLocked()
	if l.Accounts[accountID] == nil {
		l.Accounts[accountID] = map[string]int{}
	}
	if l.DayStart[accountID] == nil {
		l.DayStart[accountID] = map[string]int{}
	}
	changed := false
	if _, hasStart := l.DayStart[accountID][today]; !hasStart {
		// If today already had an older snapshot from before DayStart existed, preserve it as baseline.
		if prev, hasPrev := l.Accounts[accountID][today]; hasPrev && prev < points {
			l.DayStart[accountID][today] = prev
		} else {
			l.DayStart[accountID][today] = points
		}
		changed = true
	}
	if prev, exists := l.Accounts[accountID][today]; !exists || prev != points {
		l.Accounts[accountID][today] = points
		changed = true
	}
	if !changed {
		return
	}
	saveLocked(l)
}

// Trend7Days builds a 7-day chronological points series for either a specific account
// or the sum across all recorded accounts (when accountID == "" or "all"),
// returning (pointsSeries, todayDelta).
func Trend7Days(accountID string, livePoints map[string]int) ([]DayPoint, int) {
	mu.Lock()
	l := loadLocked()
	mu.Unlock()

	now := time.Now()
	today := now.Format("2006-01-02")

	// Collect all relevant account IDs.
	ids := map[string]bool{}
	if accountID != "" && accountID != "all" {
		ids[accountID] = true
	} else {
		for id := range l.Accounts {
			ids[id] = true
		}
		for id := range livePoints {
			if id != "" && id != "all" {
				ids[id] = true
			}
		}
	}

	// Build known sorted snapshot dates per account so earlier days carry forward cleanly
	// rather than artificially dropping to zero before first run.
	perAccountDates := map[string][]string{}
	for id := range ids {
		m := l.Accounts[id]
		var ds []string
		for d := range m {
			ds = append(ds, d)
		}
		sort.Strings(ds)
		perAccountDates[id] = ds
	}

	valueFor := func(id, date string) (int, bool) {
		if date == today {
			if lp, ok := livePoints[id]; ok && lp >= 0 {
				return lp, true
			}
		}
		m := l.Accounts[id]
		if m != nil {
			if v, ok := m[date]; ok {
				return v, true
			}
		}
		// Find latest recorded value <= date, or earliest known baseline if none yet.
		ds := perAccountDates[id]
		lastVal := -1
		for _, d := range ds {
			if d <= date {
				lastVal = m[d]
			}
		}
		if lastVal >= 0 {
			return lastVal, true
		}
		if len(ds) > 0 {
			firstDate := ds[0]
			if dsStart, ok := l.DayStart[id][firstDate]; ok && dsStart >= 0 {
				return dsStart, true
			}
			return m[firstDate], true
		}
		if lp, ok := livePoints[id]; ok && lp >= 0 {
			return lp, true
		}
		return 0, false
	}

	series := make([]DayPoint, 0, 7)
	prevPts := -1
	for offset := -6; offset <= 0; offset++ {
		day := now.AddDate(0, 0, offset)
		dateStr := day.Format("2006-01-02")
		total := 0
		any := false
		for id := range ids {
			if v, ok := valueFor(id, dateStr); ok {
				total += v
				any = true
			}
		}
		if !any {
			total = 0
		}
		delta := 0
		if prevPts >= 0 {
			delta = total - prevPts
		}
		series = append(series, DayPoint{
			Date:   dateStr,
			Label:  day.Format("01-02"),
			Points: total,
			Delta:  delta,
		})
		prevPts = total
	}

	todayDelta := 0
	if len(series) >= 2 {
		todayDelta = series[len(series)-1].Points - series[len(series)-2].Points
	}
	return series, todayDelta
}
