package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlett-dev/anytype-extension-mcp/quality"
)

type qualityFixture struct {
	objects map[string]map[string]any
	writes  int
	ignore  bool
}

func qualityServer(t *testing.T) (*mcpServer, *qualityFixture) {
	t.Helper()
	f := &qualityFixture{objects: map[string]map[string]any{}}
	prop := map[string]any{"id": "prop-text", "key": "text", "format": "text"}
	media := map[string]any{"id": "prop-media", "key": "media", "format": "files"}
	typ := map[string]any{"id": "type-entry", "key": "entry", "properties": []any{prop, media}}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		path := strings.TrimPrefix(r.URL.Path, "/v1/spaces/s")
		switch {
		case path == "/properties":
			send(map[string]any{"data": []any{prop, media}, "pagination": map[string]any{"has_more": false}})
		case path == "/types":
			send(map[string]any{"data": []any{typ}, "pagination": map[string]any{"has_more": false}})
		case path == "/types/type-entry":
			send(map[string]any{"type": typ})
		case path == "/types/type-entry/templates":
			send(map[string]any{"data": []any{}, "pagination": map[string]any{"has_more": false}})
		case path == "/objects" && r.Method == "GET":
			rows := []any{}
			for _, o := range f.objects {
				rows = append(rows, o)
			}
			send(map[string]any{"data": rows, "pagination": map[string]any{"has_more": false}})
		case path == "/objects" && r.Method == "POST":
			f.writes++
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			o := map[string]any{"id": "created", "name": b["name"], "type": typ, "properties": []any{}, "archived": false}
			if !f.ignore {
				o["properties"] = b["properties"]
			}
			f.objects["created"] = o
			send(map[string]any{"object": o})
		case strings.HasPrefix(path, "/objects/"):
			id := strings.TrimPrefix(path, "/objects/")
			o := f.objects[id]
			if o == nil {
				w.WriteHeader(404)
				send(map[string]any{"error": "missing"})
				return
			}
			if r.Method == "PATCH" {
				f.writes++
				var b map[string]any
				_ = json.NewDecoder(r.Body).Decode(&b)
				for k, v := range b {
					if !f.ignore {
						o[k] = v
					}
				}
			}
			send(map[string]any{"object": o})
		default:
			w.WriteHeader(404)
			send(map[string]any{"error": "unexpected endpoint"})
		}
	}))
	t.Cleanup(h.Close)
	return &mcpServer{cfg: serverConfig{apiBaseURL: h.URL, apiKey: "test", timeout: time.Second}, qualityNative: func(string, string) (map[string]any, error) { return map[string]any{}, nil }}, f
}
func TestQualityCreateBatchRejectsDuplicateBeforeSecondWrite(t *testing.T) {
	s, f := qualityServer(t)
	r, err := s.toolObjectsCreateCompactMany(map[string]any{"space_id": "s", "items": []any{map[string]any{"type_key": "entry", "name": "Same"}, map[string]any{"type_key": "entry", "name": "same"}}})
	if err != nil || f.writes != 1 || r["ok_count"] != 1 || r["error_count"] != 1 {
		t.Fatalf("%v %v writes=%d", r, err, f.writes)
	}
	items := r["objects"].([]map[string]any)
	if items[1]["status"] != "needs_clarification" || items[1]["written"] != false {
		t.Fatalf("not actionable: %v", items[1])
	}
}
func TestQualityPostWriteMismatchIsNotCountedAsSuccess(t *testing.T) {
	s, f := qualityServer(t)
	f.ignore = true
	r, err := s.toolObjectsCreateCompactMany(map[string]any{"space_id": "s", "items": []any{map[string]any{"type_key": "entry", "name": "Name", "properties": []any{map[string]any{"key": "text", "text": "requested"}}}}})
	if err != nil || r["ok_count"] != 0 || r["error_count"] != 1 {
		t.Fatalf("false success: %v %v", r, err)
	}
	entry := r["objects"].([]map[string]any)[0]
	if entry["created"] != true || entry["object_id"] != "created" || entry["quality"] == nil {
		t.Fatalf("created ID lost: %v", entry)
	}
}
func TestQualityUpdateBlocksUnknownPropertiesAndPreservesOldValue(t *testing.T) {
	s, f := qualityServer(t)
	f.objects["id"] = map[string]any{"id": "id", "name": "Old", "type": map[string]any{"key": "entry"}}
	_, err := s.toolObjectUpdateCompact(map[string]any{"space_id": "s", "object_id": "id", "properties": []any{map[string]any{"key": "unknown", "text": "value"}}})
	if err == nil || f.writes != 0 || f.objects["id"]["name"] != "Old" {
		t.Fatalf("unexpected write: %v %v", f, err)
	}
}
func TestQualityAuditDryRunThenRepairAndIdempotence(t *testing.T) {
	s, f := qualityServer(t)
	f.objects["id"] = map[string]any{"id": "id", "name": "Existing", "type": map[string]any{"key": "entry"}, "properties": []any{}}
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(`{"spaces":{"s":{"types":{"entry":{"defaults":[{"key":"text","text":"default"}]}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANYTYPE_QUALITY_CONFIG", path)
	args := map[string]any{"space_id": "s", "object_ids": []any{"id"}, "include_views": false}
	r, err := s.toolQualityAudit(args)
	if err != nil || f.writes != 0 || r["repaired_count"] != 0 {
		t.Fatalf("dry run wrote: %v %v", r, err)
	}
	args["mode"] = "repair"
	r, err = s.toolQualityAudit(args)
	if err != nil || f.writes != 1 || r["repaired_count"] != 1 {
		t.Fatalf("repair: %v %v writes=%d", r, err, f.writes)
	}
	r, err = s.toolQualityAudit(args)
	if err != nil || f.writes != 1 || r["repaired_count"] != 0 {
		t.Fatalf("not idempotent: %v %v", r, err)
	}
}
func TestQualityPolicyFailureDoesNotDisableValidation(t *testing.T) {
	s, f := qualityServer(t)
	path := filepath.Join(t.TempDir(), "policy.json")
	_ = os.WriteFile(path, []byte(`{"spaces":{},"typo":true}`), 0600)
	t.Setenv("ANYTYPE_QUALITY_CONFIG", path)
	_, err := s.toolObjectsCreateCompactMany(map[string]any{"space_id": "s", "items": []any{map[string]any{"type_key": "entry", "name": "Name"}}})
	if err != nil {
		t.Fatal(err)
	}
	if f.writes != 0 {
		t.Fatal("bad policy silently disabled validation")
	}
}
func TestQualityClarificationUsesStructuredContent(t *testing.T) {
	s, _ := qualityServer(t)
	r := testRPC(t, s, "tools/call", map[string]any{"name": "update-object-compact", "arguments": map[string]any{"space_id": "s", "object_id": "missing", "name": "x"}})
	if r.Result.(map[string]any)["isError"] != true {
		t.Fatal("missing object accepted")
	}
}

// REST v1 reports file objects with layout "basic"; v0.50.0 checked the layout
// and refused every real file for a files property.
func TestQualityFilePropertyAcceptsFilesAndRejectsPages(t *testing.T) {
	s, f := qualityServer(t)
	file := func(id, typ string) map[string]any {
		return map[string]any{"id": id, "name": id, "layout": "basic", "archived": false, "type": map[string]any{"key": typ}}
	}
	f.objects["pdf"] = file("pdf", "file")
	f.objects["img"] = file("img", "image")
	f.objects["page"] = file("page", "page")
	f.objects["id"] = map[string]any{"id": "id", "name": "Exam", "type": map[string]any{"key": "entry"}, "properties": []any{}}
	r, err := s.toolObjectUpdateCompact(map[string]any{"space_id": "s", "object_id": "id", "properties": []any{map[string]any{"key": "media", "files": []any{"pdf", "img"}}}})
	if err != nil || f.writes != 1 {
		t.Fatalf("files refused: %v %v writes=%d", r, err, f.writes)
	}
	_, err = s.toolObjectUpdateCompact(map[string]any{"space_id": "s", "object_id": "id", "properties": []any{map[string]any{"key": "media", "files": []any{"pdf", "page"}}}})
	if err == nil || f.writes != 1 {
		t.Fatalf("page accepted as file: %v writes=%d", err, f.writes)
	}
	r, err = s.toolQualityAudit(map[string]any{"space_id": "s", "object_ids": []any{"id"}, "include_views": false})
	if err != nil {
		t.Fatal(err)
	}
	entry := r["objects"].([]map[string]any)[0]
	if issues, _ := entry["clarifications"].([]quality.Issue); len(issues) != 0 {
		t.Fatalf("stored files flagged: %v", issues)
	}
}
