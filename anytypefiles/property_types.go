package anytypefiles

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/anyproto/anytype-heart/core/domain"
	"github.com/anyproto/anytype-heart/pb"
	"github.com/anyproto/anytype-heart/pkg/lib/bundle"
	"github.com/anyproto/anytype-heart/pkg/lib/pb/model"
	"github.com/gogo/protobuf/proto"
)

type PropertyTypeRestrictions struct {
	PropertyID     string              `json:"property_id"`
	PropertyKey    string              `json:"property_key"`
	AllowedTypeIDs []string            `json:"allowed_type_ids"`
	AllowedTypes   []map[string]string `json:"allowed_types"`
	Unrestricted   bool                `json:"unrestricted"`
	Unresolved     []string            `json:"unresolved_type_references,omitempty"`
}

// activeTypeDefinitions reads Anytype's schema, including the mapping from
// bundled ot-* references to this workspace's actual type IDs.
func (c *Client) activeTypeDefinitions(ctx context.Context, spaceID string) (map[string]map[string]string, error) {
	records, err := c.searchAll(ctx, &pb.RpcObjectSearchRequest{SpaceId: spaceID, Filters: []*model.BlockContentDataviewFilter{{RelationKey: "resolvedLayout", Condition: model.BlockContentDataviewFilter_Equal, Value: toProtoValue(float64(model.ObjectType_objectType))}}, Keys: []string{"id", "name", "apiObjectKey", "uniqueKey"}}, "active object types")
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for _, r := range records {
		id := r.GetFields()["id"].GetStringValue()
		unique := r.GetFields()["uniqueKey"].GetStringValue()
		key := r.GetFields()["apiObjectKey"].GetStringValue()
		if key == "" {
			key = strings.TrimPrefix(unique, "ot-")
		}
		t := map[string]string{"id": id, "key": key, "name": r.GetFields()["name"].GetStringValue()}
		out[id] = t
		if unique != "" {
			out[unique] = t
		}
		out[key] = t
	}
	return out, nil
}
func (c *Client) propertyTypeTarget(ctx context.Context, spaceID, propertyID string) (map[string]any, error) {
	keys, err := c.loadRelationKeys(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	internal, ok := keys.keyByID[propertyID]
	if !ok {
		return nil, fmt.Errorf("property_id must name an active property in this workspace")
	}
	if keys.formats[internal] != model.RelationFormat_object {
		return nil, fmt.Errorf("property must have objects format")
	}
	fields, err := c.objectDetails(ctx, spaceID, propertyID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"key": internal, "fields": fields, "api_key": func() string {
		k := keys.apiKey(internal)
		if k == "" {
			k = internal
		}
		return k
	}()}, nil
}
func (c *Client) ReadPropertyObjectTypes(ctx context.Context, spaceID, propertyID string) (PropertyTypeRestrictions, error) {
	target, err := c.propertyTypeTarget(ctx, spaceID, propertyID)
	if err != nil {
		return PropertyTypeRestrictions{}, err
	}
	fields, err := c.objectDetails(ctx, spaceID, propertyID)
	if err != nil {
		return PropertyTypeRestrictions{}, err
	}
	defs, err := c.activeTypeDefinitions(ctx, spaceID)
	if err != nil {
		return PropertyTypeRestrictions{}, err
	}
	out := PropertyTypeRestrictions{PropertyID: propertyID, PropertyKey: target["api_key"].(string), AllowedTypeIDs: []string{}, AllowedTypes: []map[string]string{}}
	for _, v := range fields["relationFormatObjectTypes"].GetListValue().GetValues() {
		ref := v.GetStringValue()
		if t := defs[ref]; t != nil {
			out.AllowedTypeIDs = append(out.AllowedTypeIDs, t["id"])
			out.AllowedTypes = append(out.AllowedTypes, t)
		} else {
			out.Unresolved = append(out.Unresolved, ref)
		}
	}
	out.Unrestricted = len(out.AllowedTypeIDs) == 0 && len(out.Unresolved) == 0
	return out, nil
}
func (c *Client) SetPropertyObjectTypes(ctx context.Context, spaceID, propertyID string, typeIDs []string) (PropertyTypeRestrictions, error) {
	target, err := c.propertyTypeTarget(ctx, spaceID, propertyID)
	if err != nil {
		return PropertyTypeRestrictions{}, err
	}
	if rel, err := bundle.GetRelation(domain.RelationKey(target["key"].(string))); err == nil && rel.ReadOnlyRelation {
		return PropertyTypeRestrictions{}, fmt.Errorf("Anytype marks this system property definition read-only")
	}
	defs, err := c.activeTypeDefinitions(ctx, spaceID)
	if err != nil {
		return PropertyTypeRestrictions{}, err
	}
	seen := map[string]bool{}
	for _, id := range typeIDs {
		t := defs[id]
		if t == nil || t["id"] != id {
			return PropertyTypeRestrictions{}, fmt.Errorf("allowed_type_ids must contain active type IDs from this workspace, not keys")
		}
		if seen[id] {
			return PropertyTypeRestrictions{}, fmt.Errorf("duplicate allowed type ID")
		}
		seen[id] = true
	}
	beforeFields, err := c.objectDetails(ctx, spaceID, propertyID)
	if err != nil {
		return PropertyTypeRestrictions{}, err
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	resp, err := c.rpc.ObjectSetDetails(callCtx, &pb.RpcObjectSetDetailsRequest{ContextId: propertyID, Details: []*model.Detail{{Key: "relationFormatObjectTypes", Value: toProtoValue(typeIDs)}}})
	cancel()
	if err != nil {
		return PropertyTypeRestrictions{}, err
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcObjectSetDetailsResponseError_NULL {
		return PropertyTypeRestrictions{}, fmt.Errorf("ObjectSetDetails: %s", resp.Error.Description)
	}
	if err = c.FlushTextChanges(ctx, spaceID, propertyID); err != nil {
		return PropertyTypeRestrictions{}, fmt.Errorf("restriction sent, closing before verification failed: %w", err)
	}
	after, err := c.ReadPropertyObjectTypes(ctx, spaceID, propertyID)
	if err != nil {
		return after, fmt.Errorf("restriction sent, readback failed: %w", err)
	}
	wanted := append([]string{}, typeIDs...)
	got := append([]string{}, after.AllowedTypeIDs...)
	sort.Strings(wanted)
	sort.Strings(got)
	if strings.Join(wanted, "\x00") != strings.Join(got, "\x00") || len(after.Unresolved) > 0 {
		return after, fmt.Errorf("stored type restrictions differ from requested IDs")
	}
	afterFields, err := c.objectDetails(ctx, spaceID, propertyID)
	if err != nil {
		return after, err
	}
	for _, k := range []string{"name", "apiObjectKey", "relationKey", "relationFormat", "iconEmoji", "iconImage", "iconName", "iconOption"} {
		if !proto.Equal(beforeFields[k], afterFields[k]) {
			return after, fmt.Errorf("restriction sent, but unrelated property metadata %s changed", k)
		}
	}
	return after, nil
}

// ValidatePropertyObjectTypes also powers dry-run, so a preview cannot claim
// that an ID from another workspace or a misspelled type key is applicable.
func (c *Client) ValidatePropertyObjectTypes(ctx context.Context, spaceID, propertyID string, typeIDs []string) error {
	target, err := c.propertyTypeTarget(ctx, spaceID, propertyID)
	if err != nil {
		return err
	}
	if rel, err := bundle.GetRelation(domain.RelationKey(target["key"].(string))); err == nil && rel.ReadOnlyRelation {
		return fmt.Errorf("Anytype marks this system property definition read-only")
	}
	defs, err := c.activeTypeDefinitions(ctx, spaceID)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, id := range typeIDs {
		if t := defs[id]; t == nil || t["id"] != id {
			return fmt.Errorf("allowed_type_ids must contain active type IDs from this workspace")
		}
		if seen[id] {
			return fmt.Errorf("duplicate allowed type ID")
		}
		seen[id] = true
	}
	return nil
}
