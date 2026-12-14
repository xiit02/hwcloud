package task

import (
	"strings"
	"testing"
	"time"
)

func TestSelectFreshCloudPracticeCaseRotates35DayCooldown(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	cases := []harmonyCase{
		{ID: "1", Title: "树洞留言墙", PublicRepo: "https://gitcode.com/harmony-practice-center/treehole.git"},
		{ID: "2", Title: "记账本", PublicRepo: "https://gitcode.com/harmony-practice-center/account_book.git"},
		{ID: "3", Title: "外卖模板", PublicRepo: "https://gitcode.com/harmony-practice-center/HarmonyOS-APPTMPL-Takeaway"},
	}

	hist := cloudPracticeHistory{
		Practiced: map[string]string{
			"treehole": now.AddDate(0, 0, -5).Format(time.RFC3339),
		},
	}
	name, repoURL, title := selectFreshCloudPracticeCase(cases, hist, now)
	if name != "account_book" || title != "记账本" {
		t.Fatalf("expected account_book, got name=%q title=%q", name, title)
	}
	if repoURL != "https://gitcode.com/harmony-practice-center/account_book" {
		t.Fatalf("expected stripped .git URL, got %q", repoURL)
	}
	target := buildHarmonyVersionSelectURL(name, repoURL)
	if !strings.Contains(target, "repo_name=account_book") || !strings.Contains(target, "account_book") {
		t.Fatalf("unexpected version-select URL: %s", target)
	}

	// After 40 days, treehole becomes eligible again
	expiredHist := cloudPracticeHistory{
		Practiced: map[string]string{
			"treehole": now.AddDate(0, 0, -40).Format(time.RFC3339),
		},
	}
	name2, _, _ := selectFreshCloudPracticeCase(cases, expiredHist, now)
	if name2 != "treehole" {
		t.Fatalf("expected treehole after cooldown, got %q", name2)
	}
}
