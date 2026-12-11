package account

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	if len(enabled) != 11 || enabled["daily_login"] || enabled[codeArtsDailySign] {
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
