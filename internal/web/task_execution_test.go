package web

import (
	"cloudgrow/internal/account"
	"cloudgrow/internal/config"
	"cloudgrow/internal/huawei"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func policyServer(t *testing.T) (*Server, string) {
	t.Helper()
	t.Setenv("CLOUDGROW_HOME", t.TempDir())
	s, e := NewServer("")
	if e != nil {
		t.Fatal(e)
	}
	a, e := s.store.Add("fixture-policy", "")
	if e != nil {
		t.Fatal(e)
	}
	p := map[string]bool{}
	for _, d := range account.TaskDefinitions() {
		p[d.Key] = false
	}
	if e = s.store.Update(a.ID, func(a *account.Account) { a.TaskPolicy = p }); e != nil {
		t.Fatal(e)
	}
	return s, a.ID
}
func TestDisabledCyclesNeverEnterTaskFunctions(t *testing.T) {
	s, id := policyServer(t)
	previous := config.AccountID()
	config.SetAccount(id)
	defer config.SetAccount(previous)
	for _, f := range []func() map[string]any{s.runDaily, s.runWeekly, s.runMonthlyGallery} {
		r := f()
		if r["disabled"] != true || r["ok"] != true {
			t.Fatalf("did not skip: %v", r)
		}
	}
	for _, cycle := range []string{"daily", "weekly", "monthly"} {
		done, hit, total, e := s.accountBatchDone(id, cycle)
		if e != nil || !done || hit != 0 || total != 0 {
			t.Fatal(done, hit, total, e)
		}
	}
	out := s.runPeriodicCatchup(id)
	if out.Executed || !out.OK {
		t.Fatal(out)
	}
}
func TestDisabledManualStepCreatesNoJob(t *testing.T) {
	s, id := policyServer(t)
	for _, step := range []string{"sign", "devspace", "harmony_daily", "harmony_star", "aidev_case", "codearts_sign"} {
		body, _ := json.Marshal(map[string]string{"id": id, "step": step})
		rec := httptest.NewRecorder()
		s.handleRunStep(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/step", strings.NewReader(string(body))))
		if !strings.Contains(rec.Body.String(), "已关闭") || len(s.jobs) != 0 {
			t.Fatal(rec.Body.String())
		}
	}
	for _, name := range []string{"sign", "codearts_sign", "devspace", "star", "issue", "cloud-practice", "gallery-publish"} {
		rec := httptest.NewRecorder()
		s.handleRunTask(rec, httptest.NewRequest("POST", "/api/accounts/run?id="+id+"&name="+name, nil))
		if !strings.Contains(rec.Body.String(), "已关闭") || len(s.jobs) != 0 {
			t.Fatal(name, rec.Body.String())
		}
	}
}
func TestPolicyFiltersPipelineAndCycleGuard(t *testing.T) {
	s, id := policyServer(t)
	pipeline := s.buildPipelineForAccount(id)
	for _, step := range pipeline {
		if !step.Disabled || step.Enabled || step.Done {
			t.Fatalf("unexpected enabled pipeline: %+v", step)
		}
	}
	s.recordCycleSuccess(id, "weekly")
	g := loadCycleGuard(cycleGuardPath(s, id))
	if g.WeeklyDoneISOWeek != "" {
		t.Fatal("disabled week marked complete")
	}
	s.store.Update(id, func(a *account.Account) { a.TaskPolicy[huawei.TagDailyLogin] = true })
	if len(s.selectedTags(id, "daily")) != 1 {
		t.Fatal("only sign not honored")
	}
	s.store.Update(id, func(a *account.Account) {
		for _, tag := range huawei.GrowTags["weekly"] {
			a.TaskPolicy[tag] = true
		}
	})
	s.recordCycleSuccess(id, "weekly")
	g = loadCycleGuard(cycleGuardPath(s, id))
	if g.WeeklyDoneISOWeek != isoWeekKey(time.Now()) {
		t.Fatal("full week not recorded")
	}
}
func TestDisabledStepsNotCountedAsSuccessOrFailure(t *testing.T) {
	out := summarizeSteps("测试", []map[string]any{{"ok": true, "disabled": true}, {"ok": true}})
	if out["ok"] != true || !strings.Contains(out["msg"].(string), "成功 1") || !strings.Contains(out["msg"].(string), "已关闭 1") {
		t.Fatal(out)
	}
}
