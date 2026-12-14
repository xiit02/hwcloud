package account

import "fmt"

// SetTaskPolicy commits the policy only after persistence succeeds.
func (s *Store) SetTaskPolicy(id string, policy map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.list {
		if a.ID != id {
			continue
		}
		updated := *a
		updated.TaskPolicy = cloneTaskPolicy(policy)
		if err := s.persistLocked(&updated); err != nil {
			return err
		}
		*a = updated
		return nil
	}
	return fmt.Errorf("账号不存在: %s", id)
}

// TaskDefinition describes one selectable automation task. Keys match Huawei's task tags.
type TaskDefinition struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Cycle   string `json:"cycle"`
	Mode    string `json:"mode"`
	Reward  string `json:"reward"`
	GitCode bool   `json:"gitcode"`
}

const codeArtsDailySign = "codearts_daily_sign"

var taskDefinitions = []TaskDefinition{
	{"daily_login", "每日签到", "daily", "API", "+10", false},
	{"ai_devspace_try", "AI DevSpace 体验", "daily", "Chrome", "+30", false},
	{"hm_daily_case_view", "鸿蒙浏览案例", "daily", "Chrome", "+10", false},
	{"hm_star_case_repo", "鸿蒙代码仓 Star", "daily", "GitCode", "+30", true},
	{"ai_native_daily_case", "AI 云原生实践案例", "daily", "Chrome", "+30", false},
	{"star_practice_repo", "Agent 代码仓 Star", "weekly", "GitCode", "+50", true},
	{"issue_feedback_practice_repo", "Agent 代码仓 Issue", "weekly", "GitCode", "+60", true},
	{"hm_weekly_case_experience", "鸿蒙云端实践", "weekly", "Chrome", "+100", false},
	{"ai_native_weekly_issue", "AI 云原生 Issue", "weekly", "GitCode", "+60", true},
	{"publish_work_gallery", "展览馆作品发布", "monthly", "AI", "+200", false},
	{codeArtsDailySign, "码道签到", "daily", "API", "码道积分 · 按活动", false},
}

// TaskDefinitions returns an independent ordered copy of the supported task catalogue.
func TaskDefinitions() []TaskDefinition {
	return append([]TaskDefinition(nil), taskDefinitions...)
}

func cloneTaskPolicy(policy map[string]bool) map[string]bool {
	if policy == nil {
		return nil
	}
	cloned := make(map[string]bool, len(policy))
	for key, enabled := range policy {
		cloned[key] = enabled
	}
	return cloned
}

// TaskEnabled keeps existing tasks enabled by default; CodeArts requires opt-in.
func (a *Account) TaskEnabled(key string) bool {
	for _, task := range taskDefinitions {
		if task.Key == key {
			if a != nil {
				if enabled, configured := a.TaskPolicy[key]; configured {
					return enabled
				}
			}
			return key != codeArtsDailySign
		}
	}
	return false
}

// TaskEnabledMap returns all known task decisions without sharing stored map state.
func (a *Account) TaskEnabledMap() map[string]bool {
	enabled := make(map[string]bool, len(taskDefinitions))
	for _, task := range taskDefinitions {
		enabled[task.Key] = a.TaskEnabled(task.Key)
	}
	return enabled
}
