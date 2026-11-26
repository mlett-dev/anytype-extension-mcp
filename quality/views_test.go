package quality

import (
	"os"
	"path/filepath"
	"testing"
)

func TestViewPolicyDoesNotNormalizeDifferentViews(t *testing.T) {
	views := []Object{{"id": "table", "layout": "table"}, {"id": "board", "layout": "kanban"}}
	if issues := CheckView(ViewRule{ViewID: "board", Expected: Object{"layout": "kanban"}}, views); len(issues) != 0 {
		t.Fatal(issues)
	}
	if issues := CheckView(ViewRule{ViewID: "table", Expected: Object{"layout": "kanban"}}, views); len(issues) != 1 || issues[0].Code != "view_policy_deviation" {
		t.Fatal(issues)
	}
	if String(views[0]["layout"]) != "table" {
		t.Fatal("checking rewrote views")
	}
}
func TestConfigRejectsTyposTrailingDocumentsAndInvalidRules(t *testing.T) {
	for _, content := range []string{`{"unknown":1}`, `{} {}`, `{"spaces":{"s":{"views":[{"view_id":"v"}]}}}`, `{"spaces":{"s":{"types":{"t":{"inherit":[{}]}}}}}`} {
		path := filepath.Join(t.TempDir(), "policy.json")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Fatalf("accepted %s", content)
		}
	}
}
