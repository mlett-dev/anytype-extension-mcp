package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"time"
)

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
func propertyDefinitionKeys(t map[string]any) []string {
	out := []string{}
	for _, raw := range normalizeRawProperties(t["properties"]) {
		if p, ok := raw.(map[string]any); ok {
			out = append(out, stringValue(p["key"]))
		}
	}
	sort.Strings(out)
	return out
}

// A type PATCH must preserve omitted settings, including image icons that
// REST v1 cannot report. Values of existing objects and saved views are not
// rewritten merely because a type's recommended-property list changed.
func (s *mcpServer) toolUpdateType(args map[string]any) (map[string]any, error) {
	space, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	id, err := requiredString(args, "type_id")
	if err != nil {
		return nil, err
	}
	path := "/v1/spaces/" + url.PathEscape(space) + "/types/" + url.PathEscape(id)
	payload, err := s.anytypeAPIRequest("GET", path, nil, nil)
	if err != nil {
		return nil, err
	}
	before, err := objectFromPayload(payload, "type")
	if err != nil {
		return nil, err
	}
	client, err := s.grpcClient()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	nativeBefore, err := client.QualityMetadata(context.Background(), space, id)
	if err != nil {
		return nil, err
	}
	result, err := s.toolUpdateTypeUnchecked(args)
	if err != nil {
		return nil, err
	}
	if err := s.ensureExactIcon(space, id, args); err != nil {
		result["updated"] = false
		result["verified"] = false
		result["error"] = err.Error()
		return result, nil
	}
	if err = client.FlushTextChanges(context.Background(), space, id); err != nil {
		return nil, fmt.Errorf("type write sent, flush failed: %w", err)
	}
	time.Sleep(200 * time.Millisecond)
	afterPayload, err := s.anytypeAPIRequest("GET", path, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("type write sent, readback failed: %w", err)
	}
	after, err := objectFromPayload(afterPayload, "type")
	if err != nil {
		return nil, err
	}
	nativeAfter, err := client.QualityMetadata(context.Background(), space, id)
	if err != nil {
		return nil, err
	}
	mismatches := []string{}
	for _, field := range []string{"name", "plural_name", "layout", "key"} {
		expected := before[field]
		if value, exists := args[field]; exists {
			expected = value
		}
		if !jsonEqual(expected, after[field]) {
			mismatches = append(mismatches, field)
		}
	}
	if _, changed := args["properties"]; !changed {
		if !jsonEqual(propertyDefinitionKeys(before), propertyDefinitionKeys(after)) {
			mismatches = append(mismatches, "omitted properties")
		}
	} else {
		actual := map[string]bool{}
		for _, key := range propertyDefinitionKeys(after) {
			actual[key] = true
		}
		for _, raw := range normalizeRawProperties(args["properties"]) {
			if prop, ok := raw.(map[string]any); ok && !actual[stringValue(prop["key"])] {
				mismatches = append(mismatches, "requested property "+stringValue(prop["key"]))
			}
		}
	}
	if _, changed := args["icon"]; !changed && !jsonEqual(nativeBefore["icon_state"], nativeAfter["icon_state"]) {
		mismatches = append(mismatches, "omitted icon")
	}
	if state, ok := nativeAfter["icon_state"].(map[string]any); ok && stringValue(state["file"]) != "" {
		after["icon"] = map[string]any{"format": "file", "file": state["file"]}
	}
	result["type"] = after
	result["verified"] = len(mismatches) == 0 && result["icon_applied"] != false
	result["updated"] = result["verified"]
	if len(mismatches) > 0 {
		result["mismatches"] = mismatches
		result["error"] = "type write did not preserve/achieve the requested state"
	}
	return result, nil
}
func operationVerificationFailed(result map[string]any) bool {
	return result["updated"] == false || result["verified"] == false || result["icon_applied"] == false
}
