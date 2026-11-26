package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/mlett-dev/anytype-extension-mcp/quality"
)

func (s *mcpServer) qualityEngine() (*quality.Engine, error) {
	policyPath := os.Getenv("ANYTYPE_QUALITY_CONFIG")
	if policyPath == "" && s.cfg.inRoot != "" {
		candidate := filepath.Join(filepath.Dir(s.cfg.inRoot), ".mcp-quality.json")
		if _, err := os.Stat(candidate); err == nil {
			policyPath = candidate
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	cfg, err := quality.LoadConfig(policyPath)
	if err != nil {
		return nil, fmt.Errorf("quality policy: %w", err)
	}
	e := &quality.Engine{API: s.anytypeAPIRequest, Config: cfg}
	e.Native = s.qualityNative
	if e.Native == nil {
		e.Native = func(space, id string) (map[string]any, error) {
			client, err := s.grpcClient()
			if err != nil {
				return nil, err
			}
			defer client.Close()
			return client.QualityMetadata(context.Background(), space, id)
		}
	}
	return e, nil
}
func (s *mcpServer) qualityPlan(space, id string, body map[string]any, args map[string]any, duplicates bool) (*quality.Session, *quality.Plan, error) {
	e, err := s.qualityEngine()
	if err != nil {
		return nil, nil, err
	}
	session, err := e.Open(space)
	if err != nil {
		return nil, nil, err
	}
	plan, err := session.Plan(id, body, optionalStringSlice(args, "quality_context"), duplicates)
	return session, plan, err
}
func (s *mcpServer) qualityCreate(space string, body, args map[string]any) (map[string]any, error) {
	session, plan, err := s.qualityPlan(space, "", body, args, true)
	if err != nil {
		return nil, err
	}
	if !plan.Ready() {
		return nil, &quality.Rejected{Plan: plan}
	}
	// Tag resolution already ran on caller fields; generated defaults/inheritance
	// are validated as IDs by the engine before reaching this point.
	payload, err := s.anytypeAPIRequest(http.MethodPost, "/v1/spaces/"+url.PathEscape(space)+"/objects", nil, plan.Body)
	if err != nil {
		return nil, err
	}
	obj, err := objectFromPayload(payload, "object")
	if err != nil {
		return nil, err
	}
	id := stringValue(obj["id"])
	if _, hasIcon := args["icon"]; hasIcon {
		if err := s.ensureExactIcon(space, id, args); err != nil {
			obj["quality"] = qualityReport(plan, map[string]any{"verified": false, "object_id": id, "error": err.Error()})
			payload["object"] = obj
			return payload, nil
		}
	}
	if pending := session.PendingProperties(plan, obj); len(pending) > 0 {
		repaired, patchErr := s.anytypeAPIRequest(http.MethodPatch, "/v1/spaces/"+url.PathEscape(space)+"/objects/"+url.PathEscape(id), nil, map[string]any{"properties": pending})
		if patchErr != nil {
			obj["quality"] = qualityReport(plan, map[string]any{"verified": false, "object_id": id, "error": "object created, applying exact requested properties failed: " + patchErr.Error()})
			payload["object"] = obj
			return payload, nil
		}
		if updated, readErr := objectFromPayload(repaired, "object"); readErr == nil {
			obj = updated
		}
	}
	fresh, verification := s.qualityVerify(session, plan, id)
	if fresh != nil {
		obj = fresh
	}
	obj["quality"] = qualityReport(plan, verification)
	payload["object"] = obj
	return payload, nil
}
func (s *mcpServer) qualityVerify(session *quality.Session, plan *quality.Plan, id string) (map[string]any, map[string]any) {
	// Anytype's index can lag a write. Bounded re-reads only; never repeat writes.
	var obj, report map[string]any
	if s.qualityNative == nil && s.cfg.token != "" {
		client, err := s.grpcClient()
		if err != nil {
			return nil, map[string]any{"verified": false, "error": err.Error()}
		}
		err = client.FlushTextChanges(context.Background(), session.Space, id)
		client.Close()
		if err != nil {
			return nil, map[string]any{"verified": false, "error": err.Error()}
		}
	}
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
		}
		obj, report = session.Verify(plan, id)
		if report["verified"] == true && attempt > 0 {
			break
		}
	}
	return obj, report
}
func qualityReport(p *quality.Plan, v map[string]any) map[string]any {
	return map[string]any{"template_id": p.TemplateID, "applied": p.Applied, "warnings": p.Warnings, "verification": v}
}
func qualityOK(obj map[string]any) bool {
	q, _ := obj["quality"].(map[string]any)
	if q == nil {
		return true
	}
	v, _ := q["verification"].(map[string]any)
	return v["verified"] == true
}

func (s *mcpServer) qualityToolDefs() []any {
	props := map[string]any{"space_id": spaceIDProp(), "object_id": strProp("Existing object ID for update planning; omit to plan a create."), "operation": enumProp("Plan only, no writes.", []string{"create", "update"}), "data": map[string]any{"type": "object", "description": "The existing create/update payload: type_key, name, body/markdown, template_id, properties.", "additionalProperties": true}, "quality_context": map[string]any{"type": "array", "items": strProp("Context object ID, same workspace.")}}
	return []any{
		map[string]any{"name": "quality-plan", "description": "Read live schema, choose an unambiguous template, validate properties, infer configured inheritance, and detect duplicates. Never writes. Returns a prepared body and targeted clarifications; resolve these before using the existing create/update tools.", "inputSchema": restSchema([]string{"space_id", "data"}, props)},
		map[string]any{"name": "quality-audit", "description": "Audit one workspace page by page against its own live types/templates and optional workspace policy. Dry-run by default. mode=repair fills only unambiguous missing values, rechecks before writing, then verifies stored values. Never deletes links, reapplies templates, merges duplicates or normalizes distinct views. Issues requiring decisions are returned. Repeat with next_offset until has_more=false; incomplete scans are explicitly reported.", "inputSchema": restSchema([]string{"space_id"}, map[string]any{"space_id": spaceIDProp(), "object_ids": map[string]any{"type": "array", "maxItems": 100, "items": strProp("Object ID")}, "offset": offsetProp(), "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20}, "mode": enumProp("Defaults to dry_run.", []string{"dry_run", "repair"}), "include_views": map[string]any{"type": "boolean", "default": true}})},
	}
}
func (s *mcpServer) dispatchQualityTool(name string, args map[string]any) (map[string]any, error, bool) {
	switch name {
	case "quality-plan":
		space, err := requiredString(args, "space_id")
		if err != nil {
			return nil, err, true
		}
		body, ok := args["data"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("data must be an object"), true
		}
		operation := optionalString(args, "operation")
		if operation != "" && operation != "create" && operation != "update" {
			return nil, fmt.Errorf("operation must be create or update"), true
		}
		id := optionalString(args, "object_id")
		if operation == "update" && id == "" {
			return nil, fmt.Errorf("object_id is required for update"), true
		}
		var clean map[string]any
		if id == "" {
			clean, err = createObjectRequestBody(body)
		} else {
			clean, err = updateObjectRequestBody(body)
		}
		if err != nil {
			return nil, err, true
		}
		tags := s.newLinkTagResolver(space)
		defer tags.close()
		if err = tags.resolveBodyTags(clean); err != nil {
			return nil, err, true
		}
		_, plan, err := s.qualityPlan(space, id, clean, args, id == "")
		if err != nil {
			return nil, err, true
		}
		status := "ready"
		if !plan.Ready() {
			status = "needs_clarification"
		}
		return map[string]any{"status": status, "written": false, "quality": plan}, nil, true
	case "quality-audit":
		r, e := s.toolQualityAudit(args)
		return r, e, true
	}
	return nil, nil, false
}
func (s *mcpServer) toolQualityAudit(args map[string]any) (map[string]any, error) {
	space, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	mode := optionalString(args, "mode")
	if mode == "" {
		mode = "dry_run"
	}
	if mode != "dry_run" && mode != "repair" {
		return nil, fmt.Errorf("mode must be dry_run or repair")
	}
	offset := optionalInt(args, "offset", 0)
	limit := optionalInt(args, "limit", 20)
	if offset < 0 || limit < 1 || limit > 100 {
		return nil, fmt.Errorf("offset >= 0 and limit between 1 and 100 required")
	}
	e, err := s.qualityEngine()
	if err != nil {
		return nil, err
	}
	session, err := e.Open(space)
	if err != nil {
		return nil, err
	}
	objectIDs := optionalStringSlice(args, "object_ids")
	if len(objectIDs) > 100 {
		return nil, fmt.Errorf("at most 100 object_ids")
	}
	rows := []map[string]any{}
	more := false
	if len(objectIDs) > 0 {
		for _, id := range objectIDs {
			rows = append(rows, map[string]any{"id": id})
		}
	} else {
		payload, err := s.anytypeAPIRequest("GET", "/v1/spaces/"+url.PathEscape(space)+"/objects", url.Values{"offset": {fmt.Sprint(offset)}, "limit": {fmt.Sprint(limit)}}, nil)
		if err != nil {
			return nil, err
		}
		rows = quality.Maps(payload["data"])
		more = len(rows) == limit
		if page, ok := payload["pagination"].(map[string]any); ok {
			if b, ok := page["has_more"].(bool); ok {
				more = b
			}
		}
	}
	results := []map[string]any{}
	errors := 0
	repaired := 0
	for _, row := range rows {
		id := quality.String(row["id"])
		entry := map[string]any{"object_id": id, "repaired": false}
		results = append(results, entry)
		obj, err := session.Fresh(id)
		if err != nil {
			entry["error"] = err.Error()
			errors++
			continue
		}
		plan, err := session.PlanForRepair(id, map[string]any{}, nil)
		if err != nil {
			entry["error"] = err.Error()
			errors++
			continue
		}
		issues := append([]quality.Issue{}, plan.Issues...)
		// Validate stored values without sending them back as explicit edits.
		storedLinks := []map[string]any{}
		for _, prop := range quality.Maps(obj["properties"]) {
			k := quality.String(prop["key"])
			def := session.Props[k]
			if def == nil {
				issues = append(issues, quality.Issue{Code: "unknown_property", Property: k, Question: "Stored property no longer appears in the active workspace schema."})
				continue
			}
			if def["read_only"] == true {
				continue
			}
			format := quality.String(def["format"])
			if format == "object" {
				format = "objects"
			}
			if format == "file" {
				format = "files"
			}
			storedLinks = append(storedLinks, map[string]any{"key": k, format: quality.Value(prop)})
		}
		storedPlan, err := session.Plan(id, map[string]any{"properties": storedLinks}, nil, false)
		if err != nil {
			entry["error"] = err.Error()
			errors++
			continue
		}
		for _, i := range storedPlan.Issues {
			if i.Code == "invalid_property" || i.Code == "unknown_property" {
				issues = append(issues, i)
			}
		}
		native, err := e.Native(space, id)
		if err != nil {
			entry["error"] = err.Error()
			errors++
			continue
		}
		if tid := quality.String(native["template_id"]); tid != "" && plan.Type != nil {
			ts, err := session.Templates(quality.String(plan.Type["id"]))
			if err != nil {
				entry["error"] = err.Error()
				errors++
				continue
			}
			found := false
			for _, t := range ts {
				if quality.String(t["id"]) == tid {
					found = true
				}
			}
			if !found {
				issues = append(issues, quality.Issue{Code: "template_stale", Question: "The object's source template is no longer active for its type. Decide whether to retain its content or migrate it; repair never replaces the body."})
			}
		}
		missingOptional := []string{}
		storedValues := quality.Values(obj)
		for _, prop := range quality.Maps(plan.Type["properties"]) {
			k := quality.String(prop["key"])
			if def := session.Props[k]; def != nil && def["read_only"] != true && quality.Empty(storedValues[k]) {
				missingOptional = append(missingOptional, k)
			}
		}
		entry["empty_type_properties"] = missingOptional
		entry["clarifications"] = issues
		entry["warnings"] = plan.Warnings
		entry["proposed_properties"] = plan.Body["properties"]
		if optionalBool(args, "include_views", true) {
			if blockIDs := nativeStrings(native["dataview_ids"]); len(blockIDs) > 0 {
				client, err := s.grpcClient()
				if err != nil {
					entry["view_error"] = err.Error()
					errors++
				} else {
					v, err := client.QualityViews(context.Background(), space, id, blockIDs)
					client.Close()
					if err != nil {
						entry["view_error"] = err.Error()
						errors++
					} else {
						entry["view_issues"] = v
					}
				}
			}
		}
		if optionalBool(args, "include_views", true) {
			policyIssues := []quality.Issue{}
			for _, rule := range e.Config.Spaces[space].Views {
				if rule.ObjectID != id {
					continue
				}
				actual, err := s.toolQueryInspect(map[string]any{"space_id": space, "object_id": id, "block_id": rule.BlockID})
				if err != nil {
					entry["view_error"] = err.Error()
					errors++
					continue
				}
				policyIssues = append(policyIssues, quality.CheckView(rule, quality.Maps(actual["views"]))...)
			}
			if len(policyIssues) > 0 {
				entry["view_policy_issues"] = policyIssues
			}
		}
		// No partial repairs when the object's values need a decision. A fresh
		// plan protects against changes between inspection and repair; REST has no CAS.
		if mode == "repair" && len(issues) == 0 && len(quality.Maps(plan.Body["properties"])) > 0 {
			fresh, err := session.Fresh(id)
			if err != nil {
				entry["error"] = err.Error()
				errors++
				continue
			}
			if changed := session.Changes(obj, fresh); len(changed) > 0 {
				entry["changed_fields"] = changed
				entry["error"] = "object changed during audit; rerun before repair"
				errors++
				continue
			}
			result, err := s.toolObjectUpdateCompact(map[string]any{"space_id": space, "object_id": id, "properties": quality.Clone(plan.Body)["properties"]})
			if err != nil {
				entry["error"] = err.Error()
				errors++
				continue
			}
			entry["repair_result"] = result
			entry["repaired"] = result["updated"] == true
			if result["updated"] == true {
				repaired++
			} else {
				errors++
			}
		}
	}
	out := map[string]any{"space_id": space, "mode": mode, "objects": results, "count": len(results), "error_count": errors, "repaired_count": repaired, "has_more": more, "complete": !more && errors == 0, "offset": offset}
	if more {
		out["next_offset"] = offset + len(rows)
	}
	return out, nil
}
func nativeStrings(v any) []string {
	switch a := v.(type) {
	case []string:
		return a
	case []any:
		var out []string
		for _, v := range a {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Quality results are returned regardless of compact output options: omitting
// properties must never hide a mismatch or a clarification.
func carryQuality(dst, obj map[string]any) {
	if q := obj["quality"]; q != nil {
		dst["quality"] = q
	}
}

// All compact single and batch updates enter through this boundary.
func (s *mcpServer) patchObject(spaceID, objectID string, args, body map[string]any) (map[string]any, bool, string, error) {
	session, plan, err := s.qualityPlan(spaceID, objectID, body, args, false)
	if err != nil {
		return nil, false, "", err
	}
	if !plan.Ready() {
		return nil, false, "", &quality.Rejected{Plan: plan}
	}
	// A copy: an icon removal deletes "icon" from the body it is given, and
	// verification needs to see that the removal was requested.
	obj, ok, note, err := s.patchObjectUnchecked(spaceID, objectID, args, quality.Clone(plan.Body))
	if err != nil {
		return nil, false, "", err
	}
	fresh, verification := s.qualityVerify(session, plan, objectID)
	if fresh != nil {
		obj = fresh
	}
	obj["quality"] = qualityReport(plan, verification)
	return obj, ok, note, nil
}

func withQualityParams(defs []any) []any {
	for _, raw := range defs {
		d := raw.(map[string]any)
		name := d["name"]
		if name != "create-objects-compact-many" && name != "update-object-compact" && name != "update-objects-compact-many" {
			continue
		}
		schema := d["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		context := map[string]any{"type": "array", "maxItems": 100, "description": "Context object IDs in this space, used only by configured inheritance rules. Explicit property values are always retained.", "items": map[string]any{"type": "string"}}
		props["quality_context"] = context
		if item, ok := props["items"].(map[string]any); ok {
			if shape, ok := item["items"].(map[string]any); ok {
				shape["properties"].(map[string]any)["quality_context"] = context
			}
		}
		d["description"] = d["description"].(string) + " Quality management reads the live schema before writing, applies an unambiguous template only on creation, returns clarifications for duplicates/ambiguity, and verifies requested and preserved values afterwards. Partial updates do not refill cleared fields or reapply template defaults; use quality-audit repair explicitly. quality is included regardless of compact options. A created object with failed verification must be inspected by ID rather than recreated."
	}
	return defs
}

func qualityErrorPayload(err error) map[string]any {
	if rejected, ok := err.(*quality.Rejected); ok {
		return map[string]any{"status": "needs_clarification", "written": false, "quality": rejected.Plan}
	}
	return map[string]any{"error": explainError(err.Error())}
}

func qualityWriteFailure(obj map[string]any, iconNote string) string {
	if !qualityOK(obj) {
		return "write sent, but stored values/structure could not be verified; inspect quality.verification and object_id before retrying"
	}
	return iconNote
}
