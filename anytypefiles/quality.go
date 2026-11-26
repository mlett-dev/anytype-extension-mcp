package anytypefiles

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/anyproto/anytype-heart/core/domain"
	"github.com/anyproto/anytype-heart/pb"
	"github.com/anyproto/anytype-heart/pkg/lib/bundle"
	"github.com/anyproto/anytype-heart/pkg/lib/pb/model"
	"github.com/gogo/protobuf/types"
)

// QualityMetadata exposes native metadata omitted by REST v1. This is a read
// of Anytype's own details, not a second schema or a template registry.
func (c *Client) QualityMetadata(ctx context.Context, spaceID, objectID string) (map[string]any, error) {
	if objectID == "" {
		keys, err := c.loadRelationKeys(ctx, spaceID)
		if err != nil {
			return nil, err
		}
		records, err := c.searchAll(ctx, &pb.RpcObjectSearchRequest{SpaceId: spaceID, Filters: []*model.BlockContentDataviewFilter{{RelationKey: "resolvedLayout", Condition: model.BlockContentDataviewFilter_Equal, Value: toProtoValue(float64(model.ObjectType_relation))}}}, "quality property constraints")
		if err != nil {
			return nil, err
		}
		byKey := map[string]map[string]*types.Value{}
		for _, r := range records {
			key, _ := fromProtoValue(structField(r, "relationKey")).(string)
			byKey[key] = r.GetFields()
		}
		var props []any
		for internal := range keys.internal {
			key := keys.apiKey(internal)
			if key == "" {
				key = internal
			}
			readonly := false
			maxCount := int32(0)
			var objectTypes []string
			if rel, err := bundle.GetRelation(domain.RelationKey(internal)); err == nil {
				readonly = rel.ReadOnly
				maxCount = rel.MaxCount
				for _, id := range rel.ObjectTypes {
					objectTypes = append(objectTypes, strings.TrimPrefix(id, bundle.TypePrefix))
				}
			}
			if fields := byKey[internal]; fields != nil {
				if v := fields["relationReadonlyValue"]; v != nil {
					readonly = v.GetBoolValue()
				}
				if v := fields["relationMaxCount"]; v != nil {
					maxCount = int32(v.GetNumberValue())
				}
				if v := fields["relationFormatObjectTypes"]; v != nil {
					objectTypes = nil
					for _, v := range v.GetListValue().GetValues() {
						objectTypes = append(objectTypes, strings.TrimPrefix(v.GetStringValue(), bundle.TypePrefix))
					}
				}
			}
			props = append(props, map[string]any{"key": key, "internal_key": internal, "read_only": readonly, "max_count": maxCount, "object_types": objectTypes})
		}
		return map[string]any{"properties": props}, nil
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.ObjectShow(callCtx, &pb.RpcObjectShowRequest{SpaceId: spaceID, ObjectId: objectID, ContextId: objectID})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcObjectShowResponseError_NULL {
		return nil, fmt.Errorf("ObjectShow: %s", resp.Error.Description)
	}
	view := resp.GetObjectView()
	out := map[string]any{}
	for _, d := range view.GetDetails() {
		if d.Id != objectID {
			continue
		}
		fields := d.GetDetails().GetFields()
		out["default_template_id"] = fromProtoValue(fields["defaultTemplateId"])
		out["template_id"] = fromProtoValue(fields["sourceObject"])
		out["archived"] = fromProtoValue(fields["isArchived"])
		out["icon_state"] = map[string]any{"emoji": fromProtoValue(fields["iconEmoji"]), "file": fromProtoValue(fields["iconImage"]), "name": fromProtoValue(fields["iconName"]), "option": fromProtoValue(fields["iconOption"])}
		out["target_type_id"] = fromProtoValue(fields["targetObjectType"])
		var dynamic []string
		for key := range fields["templatePlaceholders"].GetStructValue().GetFields() {
			dynamic = append(dynamic, key)
		}
		out["dynamic_properties"] = dynamic
	}
	blocks := make([]BlockInfo, 0, len(view.GetBlocks()))
	for _, b := range view.GetBlocks() {
		blocks = append(blocks, blockFromModel(b))
	}
	out["block_shape"] = qualityBlockShape(blocks, view.GetRootId())

	// Views are inspected separately in audits, including embedded dataviews.
	var dataviews []string
	for _, b := range view.GetBlocks() {
		if b.GetDataview() != nil {
			dataviews = append(dataviews, b.Id)
		}
	}
	out["dataview_ids"] = dataviews
	return out, nil
}

// QualityViews reports invalid references without flattening different views
// into one layout. An unknown key or stale template is a decision, not a reason
// to delete a column, a filter, or the user's page content.
func (c *Client) QualityViews(ctx context.Context, spaceID, objectID string, blockIDs []string) ([]map[string]any, error) {
	var issues []map[string]any
	keys, err := c.loadRelationKeys(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	for _, blockID := range blockIDs {
		info, err := c.InspectDataview(ctx, spaceID, objectID, blockID)
		if err != nil {
			return nil, err
		}
		if err = c.AnnotateAPIKeys(ctx, spaceID, info); err != nil {
			return nil, err
		}
		for _, w := range info.Warnings {
			issues = append(issues, map[string]any{"code": "view_reference", "block_id": blockID, "question": w})
		}
		for _, v := range info.Views {
			seen := map[string]bool{}
			for _, r := range v.Relations {
				if _, err := keys.resolve(r.Key); err != nil {
					issues = append(issues, map[string]any{"code": "stale_view_column", "view_id": v.ID, "property": r.Key, "question": "This column references a missing property. Choose whether to remove or replace it."})
				}
				if seen[r.Key] {
					issues = append(issues, map[string]any{"code": "duplicate_view_column", "block_id": blockID, "view_id": v.ID, "property": r.Key, "question": "This view repeats a column. Decide which width/visibility to keep."})
				}
				seen[r.Key] = true
			}
			for _, key := range []string{v.GroupRelationKey, v.CoverRelationKey} {
				if key != "" {
					if _, err := keys.resolve(key); err != nil {
						issues = append(issues, map[string]any{"code": "stale_view_property", "view_id": v.ID, "property": key, "question": "Choose an active grouping/cover property."})
					}
				}
			}
			if v.DefaultTemplateID != "" {
				n, err := c.QualityMetadata(ctx, spaceID, v.DefaultTemplateID)
				if err == nil && v.DefaultObjectTypeID != "" && n["target_type_id"] != nil && n["target_type_id"] != v.DefaultObjectTypeID {
					issues = append(issues, map[string]any{"code": "view_template_type_mismatch", "view_id": v.ID, "question": "The view's default template belongs to a different object type."})
				}
				if err != nil || n["archived"] == true {
					issues = append(issues, map[string]any{"code": "stale_view_template", "view_id": v.ID, "template_id": v.DefaultTemplateID, "question": "Choose an active template for this view."})
				}
			}
			if strings.EqualFold(v.Type, "kanban") && v.GroupRelationKey == "" {
				issues = append(issues, map[string]any{"code": "view_group_missing", "view_id": v.ID, "question": "Choose the grouping property for this kanban view."})
			}
		}
	}
	return issues, nil
}

// QualityFormat names a native relation format the way REST and the quality
// package do.
func QualityFormat(format model.RelationFormat) (string, bool) {
	switch format {
	case model.RelationFormat_longtext:
		return "text", true
	case model.RelationFormat_number:
		return "number", true
	case model.RelationFormat_status:
		return "select", true
	case model.RelationFormat_tag:
		return "multi_select", true
	case model.RelationFormat_object:
		return "objects", true
	case model.RelationFormat_file:
		return "files", true
	case model.RelationFormat_checkbox:
		return "checkbox", true
	case model.RelationFormat_date:
		return "date", true
	case model.RelationFormat_url:
		return "url", true
	case model.RelationFormat_email:
		return "email", true
	case model.RelationFormat_phone:
		return "phone", true
	}
	return "", false
}

// BundledPropertyDefinition describes a relation from heart's bundle in the
// shape of a REST property. Bundled relations exist in every space, but
// list-properties only reports the ones the space index holds, so a key like
// "starred" is valid for the native write path without appearing there.
// native_only tells the quality package that REST will not read it back.
func BundledPropertyDefinition(key string) (map[string]any, bool) {
	rel, err := bundle.GetRelation(domain.RelationKey(key))
	if err != nil {
		return nil, false
	}
	f, ok := QualityFormat(rel.Format)
	if !ok {
		return nil, false
	}
	var objectTypes []string
	for _, id := range rel.ObjectTypes {
		objectTypes = append(objectTypes, strings.TrimPrefix(id, bundle.TypePrefix))
	}
	return map[string]any{"key": key, "name": rel.Name, "format": f, "read_only": rel.ReadOnly,
		"max_count": rel.MaxCount, "object_types": objectTypes, "native_only": true}, true
}

// PreviewDetailChanges evaluates bulk operations for validation while the write
// still uses native add/remove RPCs, preserving their concurrency semantics.
// Returned values use REST keys and formats, and removed lists property keys
// explicitly unset by set:null (distinct from checkbox:false or number:0).
func (c *Client) PreviewDetailChanges(ctx context.Context, spaceID, objectID string, ops []DetailOperation) ([]map[string]any, []string, error) {
	keys, err := c.loadRelationKeys(ctx, spaceID)
	if err != nil {
		return nil, nil, err
	}
	prep := &filterPrep{c: c, ctx: ctx, spaceID: spaceID, keys: keys, options: map[string][]tagOption{}}
	current, err := c.objectDetails(ctx, spaceID, objectID)
	if err != nil {
		return nil, nil, err
	}
	values := map[string]any{}
	formats := map[string]string{}
	removed := map[string]bool{}
	for i, op := range ops {
		internal, err := keys.resolve(op.PropertyKey)
		if err != nil {
			return nil, nil, err
		}
		if err = prep.resolveTagOperation(internal, &op); err != nil {
			return nil, nil, err
		}
		if !op.HasSet && !op.HasAdd && !op.HasRemove {
			return nil, nil, fmt.Errorf("operations[%d]: pass set, add or remove", i)
		}
		format, ok := prep.format(internal)
		if !ok {
			return nil, nil, fmt.Errorf("property %s has no known format", op.PropertyKey)
		}
		f, ok := QualityFormat(format)
		if !ok {
			return nil, nil, fmt.Errorf("unsupported property format: %s", format)
		}
		formats[internal] = f
		v, present := values[internal]
		if !present {
			v = fromProtoValue(current[internal])
		}
		if op.HasSet {
			v = op.Set
			// heart stores a single id/tag set on a list property as a list of
			// one; validate it as that, not as a malformed scalar.
			if op.Set != nil && (f == "objects" || f == "files" || f == "multi_select") {
				v = asList(op.Set)
			}
			removed[internal] = op.Set == nil
			if op.Set == nil {
				if err := checkRemovable(op.PropertyKey, internal); err != nil {
					return nil, nil, err
				}
			}
		} else {
			if f != "objects" && f != "files" && f != "multi_select" && f != "select" {
				return nil, nil, fmt.Errorf("add/remove requires a list property; use set for %s", op.PropertyKey)
			}
			list := asList(v)
			if op.HasAdd {
				for _, x := range asList(op.Add) {
					if !containsValue(list, x) {
						list = append(list, x)
					}
				}
			}
			if op.HasRemove {
				for _, x := range asList(op.Remove) {
					list = dropValue(list, x)
				}
			}
			v = list
		}
		values[internal] = v
	}
	var links []map[string]any
	var removals []string
	for internal, v := range values {
		key := keys.apiKey(internal)
		if key == "" {
			key = internal
		}
		f := formats[internal]
		if removed[internal] {
			removals = append(removals, key)
		}
		if v == nil {
			switch f {
			case "objects", "files", "multi_select":
				v = []any{}
			case "checkbox":
				v = false
			case "number":
				v = float64(0)
			default:
				v = ""
			}
		}
		if f == "select" {
			a := asList(v)
			if len(a) > 1 {
				return nil, nil, fmt.Errorf("%s accepts only one tag", key)
			}
			if len(a) == 1 {
				v = a[0]
			} else {
				v = ""
			}
		}
		if f == "date" {
			if n, ok := toFloat(v); ok {
				v = time.Unix(int64(n), 0).UTC().Format(time.RFC3339)
			}
		}
		links = append(links, map[string]any{"key": key, f: v})
	}
	return links, removals, nil
}

// qualityBlockShape excludes Anytype's managed header subtree. Supplying a
// description legitimately inserts a header child and shifts sibling indexes;
// body structure must not fail verification because of that bookkeeping.
func qualityBlockShape(blocks []BlockInfo, rootID string) []any {
	byID := map[string]BlockInfo{}
	for _, b := range blocks {
		byID[b.ID] = b
	}
	skip := func(b BlockInfo) bool {
		return (b.Kind == "layout" && b.Style == "header") || b.Style == "title" || b.Style == "description"
	}
	var out []any
	seen := map[string]bool{}
	var walk func(string, string)
	walk = func(id, path string) {
		b, ok := byID[id]
		if !ok || seen[id] || skip(b) {
			return
		}
		seen[id] = true
		if id != rootID {
			entry := map[string]any{"path": path, "kind": b.Kind, "style": b.Style}
			if b.PropertyKey != "" {
				entry["property_key"] = b.PropertyKey
			}
			out = append(out, entry)
		}
		position := 0
		for _, child := range b.ChildrenIDs {
			if skip(byID[child]) {
				continue
			}
			walk(child, fmt.Sprintf("%s/%d", path, position))
			position++
		}
	}
	walk(rootID, "")
	return out
}
