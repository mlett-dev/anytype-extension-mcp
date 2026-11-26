package quality

import "fmt"

// ViewRule is an explicit expectation for one existing view. It neither creates
// a view schema nor implies that different views should have the same layout.
type ViewRule struct {
	ObjectID string `json:"object_id"`
	BlockID  string `json:"block_id,omitempty"`
	ViewID   string `json:"view_id"`
	Expected Object `json:"expected"`
}

func CheckView(rule ViewRule, views []Object) []Issue {
	for _, v := range views {
		if String(v["id"]) != rule.ViewID {
			continue
		}
		var issues []Issue
		for _, key := range sortedKeys(rule.Expected) {
			if !equal(rule.Expected[key], v[key]) {
				issues = append(issues, Issue{Code: "view_policy_deviation", Property: key, Question: fmt.Sprintf("View %s differs from its configured expectation. Decide whether to update the view or the policy; repair preserves existing views.", rule.ViewID), Candidates: Object{"expected": rule.Expected[key], "actual": v[key]}})
			}
		}
		return issues
	}
	return []Issue{{Code: "view_missing", Question: "The configured view is missing. Choose an existing view or update the workspace policy."}}
}
