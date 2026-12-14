package account

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskPolicyDefaultsAndCatalogue(t *testing.T) {
	legacy := &Account{ID: "legacy"}
	definitions := TaskDefinitions()
	if len(definitions) != 11 {
		t.Fatalf("catalogue length=%d", len(definitions))
	}
	seen := map[string]bool{}
	for _, task := range definitions {
		if seen[task.Key] || task.Label == "" || task.Cycle == "" || task.Mode == "" || task.Reward == "" {
			t.Fatalf("invalid definition: %+v", task)
		}
		seen[task.Key] = true
		if legacy.TaskEnabled(task.Key) != (task.Key != codeArtsDailySign) {
			t.Fatalf("incorrect legacy task default: %s", task.Key)
		}
	}
	if legacy.TaskEnabled("unknown") {
		t.Fatal("unknown task must be disabled")
	}
	definitions[0].Key = "changed"
	if TaskDefinitions()[0].Key == "changed" {
		t.Fatal("catalogue aliases global slice")
	}
	legacy.TaskPolicy = map[string]bool{"daily_login": false, "unknown": true}
	if legacy.TaskEnabled("daily_login") || legacy.TaskEnabled("unknown") || !legacy.TaskEnabled("ai_devspace_try") {
		t.Fatal("incorrect partial policy")
	}
	enabled := legacy.TaskEnabledMap()
	if len(enabled) != 11 || enabled["daily_login"] || enabled[codeArtsDailySign] || !enabled["ai_devspace_try"] {
		t.Fatal("incorrect complete map")
	}
	enabled["daily_login"] = true
	if legacy.TaskEnabled("daily_login") {
		t.Fatal("returned map aliases policy")
	}
	raw, err := json.Marshal(TaskDefinitions()[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"key", "label", "cycle", "mode", "reward", "gitcode"} {
		if _, ok := fields[key]; !ok {
			t.Fatal("missing JSON field: " + key)
		}
	}
}

func TestAddHuaweiAccountSeparatesSamePhoneByLoginAccount(t *testing.T) {
	t.Setenv("CLOUDGROW_HOME", t.TempDir())
	t.Run("separate stable reload", func(t *testing.T) {
		store := &Store{dir: t.TempDir()}
		first, err := store.AddHuaweiAccount("13800138000", "tenant-a", "password-a", "user-a")
		if err != nil {
			t.Fatal(err)
		}
		second, err := store.AddHuaweiAccount("13800138000", "tenant-b", "password-b", "user-b")
		if err != nil {
			t.Fatal(err)
		}
		firstID, secondID := first.ID, second.ID
		if firstID == secondID || store.AccountDir(firstID) == store.AccountDir(secondID) {
			t.Fatal("same-phone accounts share a directory")
		}
		updated, err := store.AddHuaweiAccount("13800138000", "tenant-b", "new-password", "user-b")
		if err != nil || updated.ID != secondID || len(store.List()) != 2 {
			t.Fatalf("same login lost stable identity: %v", err)
		}
		if _, err := store.AddHuaweiAccount("13800138000", "tenant-b", "wrong-password", "user-a"); err == nil {
			t.Fatal("different real identity replaced credentials")
		}
		reloaded := &Store{dir: store.dir}
		if err := reloaded.load(); err != nil {
			t.Fatal(err)
		}
		a, okA := reloaded.Get(firstID)
		b, okB := reloaded.Get(secondID)
		if !okA || !okB || len(reloaded.List()) != 2 || a.Password != "password-a" || a.Username != "user-a" || b.Password != "new-password" || b.Username != "user-b" || b.LoginAccount != "tenant-b" {
			t.Fatal("persistent accounts or credentials were mixed")
		}
		again, err := reloaded.AddHuaweiAccount("13800138000", "tenant-b", "password-again", "user-b")
		if err != nil || again.ID != secondID || len(reloaded.List()) != 2 {
			t.Fatalf("reload changed login identity: %v", err)
		}
	})
	t.Run("legacy Add keeps original ID", func(t *testing.T) {
		store := &Store{dir: t.TempDir(), list: []*Account{{ID: "old-id", Phone: "13800138000", Username: "display-user", Password: "old"}}}
		a, err := store.Add("13800138000", "new")
		if err != nil || a.ID != "old-id" || a.Password != "new" || a.Username != "display-user" || a.LoginAccount != "" || len(store.List()) != 1 {
			t.Fatalf("legacy Add changed identity: %v", err)
		}
		b, err := store.AddHuaweiAccount("13800138000", "display-user", "other", "other-user")
		if err != nil || b.ID == a.ID || len(store.List()) != 2 || a.Password != "new" {
			t.Fatalf("display username treated as login identity: %v", err)
		}
	})
	t.Run("case sensitive identity", func(t *testing.T) {
		store := &Store{dir: t.TempDir()}
		a, err := store.AddHuaweiAccount("13800138000", "Tenant", "a", "a")
		if err != nil {
			t.Fatal(err)
		}
		b, err := store.AddHuaweiAccount("13800138000", "tenant", "b", "b")
		if err != nil || a.ID == b.ID || a.Password != "a" {
			t.Fatalf("case-sensitive logins were merged: %v", err)
		}
	})
	t.Run("safe directory names", func(t *testing.T) {
		store := &Store{dir: t.TempDir()}
		seen := map[string]bool{}
		for _, phone := range []string{"a/b", "a_b", "CON", "_login_staging_private", "."} {
			a, err := store.AddHuaweiAccount(phone, phone, "password", "")
			if err != nil {
				t.Fatal(err)
			}
			if invalidAccountID(a.ID) || sanitize(a.ID) != a.ID || strings.HasPrefix(strings.ToLower(a.ID), "_login_staging") || seen[strings.ToLower(a.ID)] {
				t.Fatalf("unsafe or shared account ID %q", a.ID)
			}
			seen[strings.ToLower(a.ID)] = true
		}
	})
	t.Run("persist failure leaves memory unchanged", func(t *testing.T) {
		dir := t.TempDir()
		old := &Account{ID: "existing", Phone: "13800138000", LoginAccount: "tenant-a", Username: "user-a", Password: "old"}
		store := &Store{dir: dir, list: []*Account{old}}
		if err := os.MkdirAll(filepath.Join(dir, old.ID, "account.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AddHuaweiAccount(old.Phone, old.LoginAccount, "new", "user-a"); err == nil || old.Password != "old" || len(store.List()) != 1 {
			t.Fatal("failed update polluted memory")
		}
		blocked := filepath.Join(t.TempDir(), "blocked")
		if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		newStore := &Store{dir: blocked}
		if _, err := newStore.AddHuaweiAccount("13800138000", "tenant-a", "password", "user-a"); err == nil || len(newStore.List()) != 0 {
			t.Fatal("failed creation polluted memory")
		}
	})
}

func TestStoreTaskPolicyClonesAndPersists(t *testing.T) {
	store := &Store{dir: t.TempDir(), list: []*Account{{ID: "fixture", TaskPolicy: map[string]bool{"daily_login": false}}}}
	got, _ := store.Get("fixture")
	got.TaskPolicy["daily_login"] = true
	listed := store.List()
	listed[0].TaskPolicy["daily_login"] = true
	saved, _ := store.Get("fixture")
	if saved.TaskPolicy["daily_login"] {
		t.Fatal("Get/List leaked policy map")
	}
	if err := store.Update("fixture", func(a *Account) { a.TaskPolicy = map[string]bool{"daily_login": false, "ai_devspace_try": true} }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(store.dir, "fixture", "account.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted Account
	if err = json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.TaskEnabled("daily_login") || !persisted.TaskEnabled("ai_devspace_try") {
		t.Fatal("policy did not persist")
	}
	reloaded := &Store{dir: store.dir}
	if err = reloaded.load(); err != nil {
		t.Fatal(err)
	}
	persistedCopy, _ := reloaded.Get("fixture")
	if persistedCopy.TaskEnabled("daily_login") {
		t.Fatal("policy reload lost disabled task")
	}
	old := &Account{ID: "old"}
	raw, err = json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	if _, exists := fields["task_policy"]; exists {
		t.Fatal("nil legacy policy should be omitted")
	}
}
