package web

import (
	"cloudgrow/internal/account"
	"cloudgrow/internal/config"
	"cloudgrow/internal/huawei"
	"cloudgrow/internal/task"
)

func (s *Server) taskAllowed(id, tag string) bool {
	a, ok := s.store.Get(id)
	return ok && a.TaskEnabled(tag)
}
func (s *Server) selectedTags(id, cycle string) []string {
	var tags []string
	for _, tag := range huawei.GrowTags[cycle] {
		if s.taskAllowed(id, tag) {
			tags = append(tags, tag)
		}
	}
	return tags
}
func (s *Server) legacyTasksAllowed(id string) bool {
	a, ok := s.store.Get(id)
	return ok && a.TaskPolicy == nil
}
func (s *Server) allCycleTasksEnabled(id, cycle string) bool {
	return len(s.selectedTags(id, cycle)) == len(huawei.GrowTags[cycle])
}
func disabledTaskResult(name string) map[string]any {
	return map[string]any{"ok": true, "skipped": true, "all_skipped": true, "disabled": true, "msg": name + "已关闭，跳过", "steps": []map[string]any{}}
}
func (s *Server) cycleDisabled(id, name string) bool {
	cycle := name
	if name == "monthly" || name == "gallery-publish" {
		cycle = "monthly"
	}
	if _, ok := huawei.GrowTags[cycle]; !ok {
		return false
	}
	if cycle == "daily" && s.taskAllowed(id, task.CodeArtsDailySign) {
		return false
	}
	return len(s.selectedTags(id, cycle)) == 0
}
func taskTagForAction(action string) string {
	switch action {
	case "sign", "step-sign":
		return huawei.TagDailyLogin
	case "codearts_sign", "step-codearts_sign":
		return task.CodeArtsDailySign
	case "devspace", "step-devspace":
		return huawei.TagDevSpace
	case "harmony_daily", "step-harmony_daily", "harmony-daily":
		return huawei.TagHMDailyCaseView
	case "harmony_star", "step-harmony_star", "harmony-star-run":
		return huawei.TagHMStarCaseRepo
	case "aidev_case", "step-aidev_case":
		return huawei.TagAIDevDailyCaseView
	case "star":
		return huawei.TagStarPracticeRepo
	case "issue":
		return huawei.TagIssuePracticeRepo
	case "cloud-practice":
		return huawei.TagHMWeeklyCase
	case "gallery-publish", "monthly":
		return huawei.TagPublishGallery
	}
	return ""
}
func (s *Server) skipDisabledStep(steps *[]map[string]any, tag, name string) bool {
	if s.taskAllowed(config.AccountID(), tag) {
		return false
	}
	*steps = append(*steps, map[string]any{"name": name, "ok": true, "disabled": true, "skipped": true, "msg": "已关闭，跳过"})
	return true
}

// Historical conditional extras remain enabled only without an explicit policy.
func policyForAccount(a *account.Account) map[string]bool { return a.TaskEnabledMap() }
