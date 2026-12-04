package blocklist

import (
	"sort"
	"time"
)

type Summary struct {
	Sources    []SummarySource `json:"sources"`
	TotalRules int             `json:"total_rules"`
}

type SummarySource struct {
	ID        string `json:"id"`
	RuleCount int    `json:"rule_count"`
	UpdatedAt string `json:"updated_at"`
}

func (m *Manager) Summary() Summary {
	statuses := m.Statuses()
	ids := make([]string, 0, len(statuses))
	for id := range statuses {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	summary := Summary{Sources: make([]SummarySource, 0, len(ids))}
	for _, id := range ids {
		status := statuses[id]
		updatedAt := ""
		if !status.LastUpdated.IsZero() {
			updatedAt = status.LastUpdated.UTC().Format(time.RFC3339)
		}
		ruleCount := status.ValidEntries
		summary.Sources = append(summary.Sources, SummarySource{ID: id, RuleCount: ruleCount, UpdatedAt: updatedAt})
		summary.TotalRules += ruleCount
	}
	return summary
}
