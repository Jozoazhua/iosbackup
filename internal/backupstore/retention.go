package backupstore

import (
	"sort"
	"time"
)

// RetentionRequest applies only to one active epoch and encryption generation.
// The caller must use the persisted policy; a shorter policy requires confirmation.
type RetentionRequest struct {
	Policy                Policy
	EpochID, GenerationID string
	Now                   time.Time
}
type RetentionPlan struct {
	Revision uint64            `json:"revision"`
	Delete   []string          `json:"delete"`
	Retain   map[string]string `json:"retain"`
}

// PlanRetention 按完成时间保留最近 N 份普通备份，已固定的备份另计。
func PlanRetention(c Catalog, r RetentionRequest, leases map[string]int) (RetentionPlan, error) {
	plan := RetentionPlan{Revision: c.Revision, Delete: []string{}, Retain: map[string]string{}}
	policy, err := r.Policy.Normalize()
	if err != nil || r.Now.IsZero() {
		return plan, ErrInvalid
	}
	if policy.Enabled && (!ValidID(r.EpochID) || !ValidID(r.GenerationID)) {
		return plan, ErrInvalid
	}
	var normal []Point
	var pending Point
	for _, p := range c.Points {
		if p.Manual || p.EpochID != r.EpochID || p.Generation.ID != r.GenerationID {
			continue
		}
		switch p.State {
		case "normal":
			if !p.Pinned {
				normal = append(normal, p)
			}
		case "pending":
			if pending.ID == "" || pointAfter(p, pending) {
				pending = p
			}
		default:
			return plan, ErrInvalid
		}
	}
	sort.Slice(normal, func(i, j int) bool { return pointAfter(normal[i], normal[j]) })
	keep := make(map[string]string)
	for _, p := range normal[:min(len(normal), policy.Count)] {
		keep[p.ID] = "recent"
	}
	if policy.HasCalendarRules() {
		retainLegacyWindows(normal, policy, r.Now, keep)
	}
	baselines := map[string]bool{}
	for _, id := range c.Baselines {
		baselines[id] = true
	}
	for id, p := range c.Points {
		reason := ""
		switch {
		case !policy.Enabled:
			reason = "disabled"
		case p.Pinned:
			reason = "pinned"
		case p.Manual:
			reason = "manual"
		case p.Generation.ID != r.GenerationID:
			reason = "old_generation"
		case p.EpochID != r.EpochID:
			reason = "previous_epoch"
		case baselines[id]:
			reason = "baseline"
		case leases[id] > 0:
			reason = "in_use"
		case p.State == "pending":
			if pending.ID == id {
				reason = "latest_pending"
			}
		case p.State == "normal":
			reason = keep[id]

		default:
			return plan, ErrInvalid
		}
		if reason != "" {
			plan.Retain[id] = reason
		} else {
			plan.Delete = append(plan.Delete, id)
		}
	}
	sort.Slice(plan.Delete, func(i, j int) bool { return pointAfter(c.Points[plan.Delete[j]], c.Points[plan.Delete[i]]) })
	return plan, nil
}

func retainLegacyWindows(normal []Point, policy Policy, today time.Time, keep map[string]string) {
	start := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, today.Location())
	firstDay := start.AddDate(0, 0, 1-policy.Days)
	firstWeek := start.AddDate(0, 0, -(int(start.Weekday())+6)%7-7*(policy.Weeks-1))
	firstMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, today.Location()).AddDate(0, 1-policy.Months, 0)
	weeks, months := map[string]bool{}, map[string]bool{}
	for _, p := range normal {
		at := p.CompletedAt.In(today.Location())
		if p.CompletionUnknown {
			at = p.CommittedAt.In(today.Location())
		}
		week := at.AddDate(0, 0, -(int(at.Weekday())+6)%7).Format(time.DateOnly)
		month := at.Format("2006-01")
		switch {
		case keep[p.ID] == "recent":
			// Recent backups also fill their week and month.
		case policy.Days > 0 && !at.Before(firstDay):
			keep[p.ID] = "daily"
		case policy.Weeks > 0 && !at.Before(firstWeek) && !weeks[week]:
			keep[p.ID] = "weekly"
		case policy.Months > 0 && !at.Before(firstMonth) && !months[month]:
			keep[p.ID] = "monthly"
		}
		weeks[week], months[month] = true, true
	}
}

func pointAfter(a, b Point) bool {
	if !a.CompletedAt.Equal(b.CompletedAt) {
		return a.CompletedAt.After(b.CompletedAt)
	}
	if !a.CommittedAt.Equal(b.CommittedAt) {
		return a.CommittedAt.After(b.CommittedAt)
	}
	return a.ID > b.ID
}
