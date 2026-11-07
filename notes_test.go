package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func runMessages(t *testing.T, s *mcpServer, messages ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := s.run(strings.NewReader(strings.Join(messages, "\n")+"\n"), &out); err != nil && err.Error() != "EOF" {
		t.Fatal(err)
	}
	return out.String()
}

func answers(t *testing.T, out string) []map[string]any {
	t.Helper()
	var list []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not a JSON line: %q", line)
		}
		list = append(list, m)
	}
	return list
}

func calllogNotes(m map[string]any) map[string]any {
	result, _ := m["result"].(map[string]any)
	meta, _ := result["_meta"].(map[string]any)
	notes, _ := meta["calllog"].(map[string]any)
	return notes
}

// The server keeps no log of its own; what only it knows travels in
// result._meta.calllog for a proxy to pick up, and only for its own message.
func TestNotesTravelInResultMeta(t *testing.T) {
	daemon, _, _ := fakeRenderer(t, http.StatusOK, renderReply())
	server, _ := renderTestServer(t, daemon.URL)
	render := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"object-render","arguments":{"space_id":"s","object_id":"o"}}}`
	list := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	got := answers(t, runMessages(t, server, render, render, list))
	if len(got) != 3 {
		t.Fatalf("answers: %d", len(got))
	}
	if n := calllogNotes(got[0]); n == nil || n["render_ms"] == nil || n["reused"] != nil {
		t.Errorf("first render notes: %v", n)
	}
	if n := calllogNotes(got[1]); n == nil || n["reused"] != "render" {
		t.Errorf("second render notes: %v", n)
	}
	if n := calllogNotes(got[2]); n != nil {
		t.Errorf("notes leaked into the next message: %v", n)
	}
}

func TestAttachNotesKeepsExistingMeta(t *testing.T) {
	resp := rpcResponse{Result: map[string]any{"_meta": map[string]any{"openai/x": 1}}}
	attachNotes(&resp, map[string]any{"cut": 3})
	meta := resp.Result.(map[string]any)["_meta"].(map[string]any)
	if meta["openai/x"] != 1 || meta["calllog"].(map[string]any)["cut"] != 3 {
		t.Errorf("meta: %v", meta)
	}
	plain := rpcResponse{Result: map[string]any{"tools": []any{}}}
	attachNotes(&plain, nil)
	if _, ok := plain.Result.(map[string]any)["_meta"]; ok {
		t.Errorf("_meta added without notes")
	}
}
