package main

import (
	"context"
	"fmt"
)

func (s *mcpServer) propertyTypeToolDefs() []any {
	props := map[string]any{"space_id": spaceIDProp(), "property_id": strProp("Active objects-format property ID from list-properties; not its key.")}
	writes := map[string]any{}
	for k, v := range props {
		writes[k] = v
	}
	writes["allowed_type_ids"] = map[string]any{"type": "array", "description": "Complete allowed object-type IDs from this workspace's list-types-compact. [] explicitly removes the restriction. Existing property values are never changed.", "items": strProp("Object-type ID"), "maxItems": 100}
	writes["apply"] = map[string]any{"type": "boolean", "default": false, "description": "False previews current and requested restrictions; true writes and verifies after closing/reopening the property."}
	return []any{map[string]any{"name": "property-get-object-types", "description": "Read the actual object-type restriction used by Anytype's object picker. REST get-property does not expose it. Returns resolved allowed type IDs/names, unrestricted, and any stale type references. Read-only.", "inputSchema": restSchema([]string{"space_id", "property_id"}, props)}, map[string]any{"name": "property-set-object-types", "description": "Preview or change the allowed object types of an existing objects-format property (e.g. a person-only relationship). Uses native Anytype metadata. Dry-run unless apply=true. Replaces only the restriction, preserves property name/key/icon and all object values, and reads the saved constraint back after reopening. Never changes other workspace properties.", "inputSchema": restSchema([]string{"space_id", "property_id", "allowed_type_ids"}, writes)}}
}
func (s *mcpServer) dispatchPropertyTypeTool(name string, args map[string]any) (map[string]any, error, bool) {
	if name != "property-get-object-types" && name != "property-set-object-types" {
		return nil, nil, false
	}
	space, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err, true
	}
	id, err := requiredString(args, "property_id")
	if err != nil {
		return nil, err, true
	}
	client, err := s.grpcClient()
	if err != nil {
		return nil, err, true
	}
	defer client.Close()
	before, err := client.ReadPropertyObjectTypes(context.Background(), space, id)
	if err != nil {
		return nil, err, true
	}
	if name == "property-get-object-types" {
		return map[string]any{"space_id": space, "restrictions": before}, nil, true
	}
	raw, exists := args["allowed_type_ids"]
	if !exists || raw == nil {
		return nil, fmt.Errorf("allowed_type_ids must be explicit; [] clears restrictions"), true
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("allowed_type_ids must be a string array"), true
	}
	if len(list) > 100 {
		return nil, fmt.Errorf("at most 100 allowed types"), true
	}
	ids := []string{}
	for _, v := range list {
		s, ok := v.(string)
		if !ok || s == "" {
			return nil, fmt.Errorf("allowed_type_ids must contain nonempty IDs"), true
		}
		ids = append(ids, s)
	}
	if err := client.ValidatePropertyObjectTypes(context.Background(), space, id, ids); err != nil {
		return nil, err, true
	}
	out := map[string]any{"space_id": space, "property_id": id, "before": before, "requested_type_ids": ids, "updated": false, "dry_run": !optionalBool(args, "apply", false)}
	if !optionalBool(args, "apply", false) {
		return out, nil, true
	}
	after, err := client.SetPropertyObjectTypes(context.Background(), space, id, ids)
	out["restrictions"] = after
	if err != nil {
		out["error"] = err.Error()
		out["verified"] = false
		return out, nil, true
	}
	out["updated"] = true
	out["verified"] = true
	return out, nil, true
}
