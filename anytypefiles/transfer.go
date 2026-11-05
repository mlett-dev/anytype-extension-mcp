package anytypefiles

// Export, import and version history.
//
// None of this is reachable through the public REST API. Export and import work
// on the anytype-heart server's own filesystem, so paths handed to them must be
// server paths — the tool layer maps them from the shared input and output
// roots the file tools already use.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anyproto/anytype-heart/core/domain"
	"github.com/anyproto/anytype-heart/pb"
	"github.com/anyproto/anytype-heart/pkg/lib/bundle"
	"github.com/anyproto/anytype-heart/pkg/lib/pb/model"
	"github.com/gogo/protobuf/types"
)

var exportFormats = map[string]model.ExportFormat{
	"markdown": model.Export_Markdown,
	"md":       model.Export_Markdown,
	"protobuf": model.Export_Protobuf,
	"pb":       model.Export_Protobuf,
	"json":     model.Export_JSON,
}

var importTypes = map[string]model.ImportType{
	"notion":   model.Import_Notion,
	"markdown": model.Import_Markdown,
	"md":       model.Import_Markdown,
	"pb":       model.Import_Pb,
	"protobuf": model.Import_Pb,
	"html":     model.Import_Html,
	"txt":      model.Import_Txt,
	"csv":      model.Import_Csv,
	"obsidian": model.Import_Obsidian,
}

// ExportFormatNames lists the accepted export formats, for tool schemas.
func ExportFormatNames() []string { return []string{"markdown", "protobuf", "json"} }

// ImportTypeNames lists the accepted import sources, for tool schemas.
func ImportTypeNames() []string {
	return []string{"markdown", "html", "txt", "csv", "protobuf", "obsidian", "notion"}
}

// ExportOptions controls a multi-object export.
type ExportOptions struct {
	Path             string
	ObjectIDs        []string
	Format           string
	Zip              bool
	IncludeNested    bool
	IncludeFiles     bool
	IncludeArchived  bool
	IncludeBacklinks bool
	MarkdownSchema   bool
}

// ImportOptions controls an import run.
type ImportOptions struct {
	Type                  string
	Paths                 []string
	NotionAPIKey          string
	UpdateExistingObjects bool
	NoCollection          bool
	CollectionTitle       string
	CsvUseFirstRowAsNames bool
	CsvDelimiter          string
	CsvTransposed         bool
}

// ImportResult reports what an import produced — as far as anytype-heart is
// willing to say, which in v0.50.8 is nothing at all: see ImportObjects.
type ImportResult struct {
	ObjectsCount int64  `json:"objects_count"`
	CollectionID string `json:"collection_id,omitempty"`
}

// ObjectVersion is one entry of an object's version history.
type ObjectVersion struct {
	ID         string `json:"id"`
	AuthorName string `json:"author_name,omitempty"`
	AuthorID   string `json:"author_id,omitempty"`
	Time       string `json:"time,omitempty"`
	Unix       int64  `json:"unix,omitempty"`
	GroupID    int64  `json:"group_id,omitempty"`
}

// ExportObject renders one object and returns its content directly, without
// touching the filesystem. Handy for reading a page as markdown in one call.
func (c *Client) ExportObject(ctx context.Context, spaceID, objectID, format string) (string, error) {
	if strings.TrimSpace(objectID) == "" {
		return "", errors.New("object_id is required")
	}
	exportFormat, err := lookupEnum(exportFormats, format, "export format", true)
	if err != nil {
		return "", err
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.ObjectExport(callCtx, &pb.RpcObjectExportRequest{
		SpaceId: spaceID, ObjectId: objectID, Format: exportFormat,
	})
	if err != nil {
		return "", fmt.Errorf("gRPC ObjectExport failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcObjectExportResponseError_NULL {
		return "", fmt.Errorf("ObjectExport error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	return resp.Result, nil
}

// ExportObjects writes objects to a directory on the server and reports where
// they landed and how many succeeded.
func (c *Client) ExportObjects(ctx context.Context, spaceID string, opts ExportOptions) (string, int32, error) {
	if strings.TrimSpace(opts.Path) == "" {
		return "", 0, errors.New("an output path is required")
	}
	exportFormat, err := lookupEnum(exportFormats, opts.Format, "export format", true)
	if err != nil {
		return "", 0, err
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.ObjectListExport(callCtx, &pb.RpcObjectListExportRequest{
		SpaceId: spaceID, Path: opts.Path, ObjectIds: opts.ObjectIDs,
		Format: exportFormat, Zip: opts.Zip,
		IncludeNested: opts.IncludeNested, IncludeFiles: opts.IncludeFiles,
		IncludeArchived: opts.IncludeArchived, IncludeBacklinks: opts.IncludeBacklinks,
		MdIncludePropertiesAndSchema: opts.MarkdownSchema,
		NoProgress:                   true,
	})
	if err != nil {
		return "", 0, fmt.Errorf("gRPC ObjectListExport failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcObjectListExportResponseError_NULL {
		return "", 0, fmt.Errorf("ObjectListExport error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	return resp.Path, resp.Succeed, nil
}

// ImportObjects brings external content into a space.
//
// The import is fire-and-forget. anytype-heart runs it asynchronously and its
// middleware throws the result away — ObjectImport literally returns an empty
// response, so ObjectsCount, CollectionId and even the error field are always
// zero regardless of what happened (verified in core/object.go of v0.50.8, and
// live: a markdown import that created two pages still reported zero).
//
// A nil error therefore means "the import was accepted", never "the import
// succeeded". Callers must verify by looking for the objects afterwards, and
// should allow a moment for them to appear.
func (c *Client) ImportObjects(ctx context.Context, spaceID string, opts ImportOptions) (ImportResult, error) {
	importType, err := lookupEnum(importTypes, opts.Type, "import type", false)
	if err != nil {
		return ImportResult{}, err
	}

	req := &pb.RpcObjectImportRequest{
		SpaceId:               spaceID,
		Type:                  importType,
		UpdateExistingObjects: opts.UpdateExistingObjects,
		Mode:                  pb.RpcObjectImportRequest_IGNORE_ERRORS,
		NoProgress:            true,
	}

	// Notion pulls from its API and takes no paths; every other source reads
	// files, so a missing path there is a caller error rather than an empty run.
	if importType == model.Import_Notion {
		if strings.TrimSpace(opts.NotionAPIKey) == "" {
			return ImportResult{}, errors.New("notion_api_key is required for a Notion import")
		}
		req.Params = &pb.RpcObjectImportRequestParamsOfNotionParams{
			NotionParams: &pb.RpcObjectImportRequestNotionParams{ApiKey: opts.NotionAPIKey},
		}
	} else {
		if len(opts.Paths) == 0 {
			return ImportResult{}, errors.New("at least one path is required")
		}
		switch importType {
		case model.Import_Markdown, model.Import_Obsidian:
			req.Params = &pb.RpcObjectImportRequestParamsOfMarkdownParams{
				MarkdownParams: &pb.RpcObjectImportRequestMarkdownParams{
					Path: opts.Paths, NoCollection: opts.NoCollection,
				},
			}
		case model.Import_Html:
			req.Params = &pb.RpcObjectImportRequestParamsOfHtmlParams{
				HtmlParams: &pb.RpcObjectImportRequestHtmlParams{Path: opts.Paths},
			}
		case model.Import_Txt:
			req.Params = &pb.RpcObjectImportRequestParamsOfTxtParams{
				TxtParams: &pb.RpcObjectImportRequestTxtParams{Path: opts.Paths},
			}
		case model.Import_Csv:
			delimiter := opts.CsvDelimiter
			if delimiter == "" {
				delimiter = ","
			}
			req.Params = &pb.RpcObjectImportRequestParamsOfCsvParams{
				CsvParams: &pb.RpcObjectImportRequestCsvParams{
					Path: opts.Paths, Delimiter: delimiter,
					UseFirstRowForRelations: opts.CsvUseFirstRowAsNames,
					TransposeRowsAndColumns: opts.CsvTransposed,
				},
			}
		case model.Import_Pb:
			req.Params = &pb.RpcObjectImportRequestParamsOfPbParams{
				PbParams: &pb.RpcObjectImportRequestPbParams{
					Path: opts.Paths, NoCollection: opts.NoCollection,
					CollectionTitle: opts.CollectionTitle,
				},
			}
		default:
			return ImportResult{}, fmt.Errorf("unsupported import type %q", opts.Type)
		}
	}

	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.ObjectImport(callCtx, req)
	if err != nil {
		return ImportResult{}, fmt.Errorf("gRPC ObjectImport failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcObjectImportResponseError_NULL {
		return ImportResult{}, fmt.Errorf("ObjectImport error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	return ImportResult{ObjectsCount: resp.ObjectsCount, CollectionID: resp.CollectionId}, nil
}

// ListVersions returns an object's edit history, newest first.
func (c *Client) ListVersions(ctx context.Context, objectID, beforeVersionID string, limit int32) ([]ObjectVersion, error) {
	if strings.TrimSpace(objectID) == "" {
		return nil, errors.New("object_id is required")
	}
	if limit <= 0 {
		limit = 30
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.HistoryGetVersions(callCtx, &pb.RpcHistoryGetVersionsRequest{
		ObjectId: objectID, LastVersionId: beforeVersionID, Limit: limit,
	})
	if err != nil {
		return nil, fmt.Errorf("gRPC HistoryGetVersions failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcHistoryGetVersionsResponseError_NULL {
		return nil, fmt.Errorf("HistoryGetVersions error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	out := make([]ObjectVersion, 0, len(resp.Versions))
	for _, v := range resp.Versions {
		entry := ObjectVersion{
			ID: v.Id, AuthorName: v.AuthorName, AuthorID: v.AuthorId,
			Unix: v.Time, GroupID: v.GroupId,
		}
		if v.Time > 0 {
			entry.Time = time.Unix(v.Time, 0).UTC().Format(time.RFC3339)
		}
		out = append(out, entry)
	}
	return out, nil
}

// MemberNames maps participant ids (a version's author) to member names, in
// one search. Ids it cannot name are left out.
func (c *Client) MemberNames(ctx context.Context, spaceID string, participantIDs []string) map[string]string {
	out := map[string]string{}
	if len(participantIDs) == 0 {
		return out
	}
	ids := make([]*types.Value, 0, len(participantIDs))
	for _, id := range participantIDs {
		ids = append(ids, &types.Value{Kind: &types.Value_StringValue{StringValue: id}})
	}
	records, err := c.searchAll(ctx, &pb.RpcObjectSearchRequest{
		SpaceId: spaceID,
		Filters: []*model.BlockContentDataviewFilter{{
			RelationKey: "id", Condition: model.BlockContentDataviewFilter_In,
			Value: &types.Value{Kind: &types.Value_ListValue{ListValue: &types.ListValue{Values: ids}}},
		}},
		Keys: []string{"id", "name"},
	}, "the authors")
	if err != nil {
		return out
	}
	for _, r := range records {
		id, _ := fromProtoValue(structField(r, "id")).(string)
		name, _ := fromProtoValue(structField(r, "name")).(string)
		if id != "" && name != "" {
			out[id] = name
		}
	}
	return out
}

// ShowVersion reads the blocks of an object as they were in one version,
// without changing anything.
func (c *Client) ShowVersion(ctx context.Context, objectID, versionID string) ([]BlockInfo, error) {
	if strings.TrimSpace(versionID) == "" {
		return nil, errors.New("version_id is required")
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.HistoryShowVersion(callCtx, &pb.RpcHistoryShowVersionRequest{
		ObjectId: objectID, VersionId: versionID,
	})
	if err != nil {
		return nil, fmt.Errorf("gRPC HistoryShowVersion failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcHistoryShowVersionResponseError_NULL {
		return nil, fmt.Errorf("HistoryShowVersion error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	blocks := make([]BlockInfo, 0, len(resp.GetObjectView().GetBlocks()))
	for _, b := range resp.GetObjectView().GetBlocks() {
		blocks = append(blocks, blockFromModel(b))
	}
	return blocks, nil
}

// RestoreVersion rolls an object back to an earlier version.
func (c *Client) RestoreVersion(ctx context.Context, objectID, versionID string) error {
	if strings.TrimSpace(versionID) == "" {
		return errors.New("version_id is required")
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.HistorySetVersion(callCtx, &pb.RpcHistorySetVersionRequest{
		ObjectId: objectID, VersionId: versionID,
	})
	if err != nil {
		return fmt.Errorf("gRPC HistorySetVersion failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcHistorySetVersionResponseError_NULL {
		return fmt.Errorf("HistorySetVersion error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	return nil
}

// DuplicateObject copies an object and returns the new id.
func (c *Client) DuplicateObject(ctx context.Context, objectID string) (string, error) {
	if strings.TrimSpace(objectID) == "" {
		return "", errors.New("object_id is required")
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.ObjectDuplicate(callCtx, &pb.RpcObjectDuplicateRequest{ContextId: objectID})
	if err != nil {
		return "", fmt.Errorf("gRPC ObjectDuplicate failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcObjectDuplicateResponseError_NULL {
		return "", fmt.Errorf("ObjectDuplicate error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	return resp.Id, nil
}

// CreateTemplateFromObject turns an existing object into a template for its
// type and returns the new template's id.
func (c *Client) CreateTemplateFromObject(ctx context.Context, objectID string) (string, error) {
	if strings.TrimSpace(objectID) == "" {
		return "", errors.New("object_id is required")
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.TemplateCreateFromObject(callCtx, &pb.RpcTemplateCreateFromObjectRequest{
		ContextId: objectID,
	})
	if err != nil {
		return "", fmt.Errorf("gRPC TemplateCreateFromObject failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcTemplateCreateFromObjectResponseError_NULL {
		return "", fmt.Errorf("TemplateCreateFromObject error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	return resp.Id, nil
}

// CloneTemplate copies an existing template.
func (c *Client) CloneTemplate(ctx context.Context, spaceID, templateID string) (string, error) {
	if strings.TrimSpace(templateID) == "" {
		return "", errors.New("template_id is required")
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.TemplateClone(callCtx, &pb.RpcTemplateCloneRequest{
		ContextId: templateID, SpaceId: spaceID,
	})
	if err != nil {
		return "", fmt.Errorf("gRPC TemplateClone failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcTemplateCloneResponseError_NULL {
		return "", fmt.Errorf("TemplateClone error (%s): %s", resp.Error.Code, resp.Error.Description)
	}
	return resp.Id, nil
}

// SetTypeFeaturedProperties sets which properties appear directly under the
// title of every object of a type — the "featured relations" row.
//
// This is deliberately type-level. The per-object RPC pair
// ObjectRelationAddFeatured/RemoveFeatured exists but refuses everything except
// the description property ("only description relation is supported",
// anytype-heart v0.50.8), so it cannot express what the GUI actually does.
//
// The ids here are property OBJECT ids (bafyrei...) from list-properties, not
// property keys.
func (c *Client) SetTypeFeaturedProperties(ctx context.Context, typeID string, propertyIDs []string) error {
	if strings.TrimSpace(typeID) == "" {
		return errors.New("type_id is required")
	}
	callCtx, cancel := c.contextWithAuth(ctx)
	defer cancel()
	resp, err := c.rpc.ObjectTypeRecommendedFeaturedRelationsSet(callCtx,
		&pb.RpcObjectTypeRecommendedFeaturedRelationsSetRequest{
			TypeObjectId: typeID, RelationObjectIds: propertyIDs,
		})
	if err != nil {
		return fmt.Errorf("gRPC ObjectTypeRecommendedFeaturedRelationsSet failed: %w", err)
	}
	if resp.Error != nil && resp.Error.Code != pb.RpcObjectTypeRecommendedFeaturedRelationsSetResponseError_NULL {
		return fmt.Errorf("ObjectTypeRecommendedFeaturedRelationsSet error (%s): %s",
			resp.Error.Code, resp.Error.Description)
	}
	return nil
}

// DetailOperation is one add/remove/set on a property of many objects.
type DetailOperation struct {
	PropertyKey string `json:"property_key"`
	Add         any    `json:"add,omitempty"`
	Remove      any    `json:"remove,omitempty"`
	Set         any    `json:"set,omitempty"`
	HasAdd      bool   `json:"-"`
	HasRemove   bool   `json:"-"`
	HasSet      bool   `json:"-"`
}

// ModifyDetailValues adds to, removes from or overwrites a property across many
// objects at once, then reads every object back and reports how the change
// landed.
//
// The point of add/remove is that they do not need a read first: adding one tag
// to fifty objects would otherwise mean fifty reads, fifty merges and fifty
// writes, with every one of them able to clobber a concurrent change.
//
// set null takes another RPC. ObjectListModifyDetailValues stores a null set
// as a key holding null, and the app's properties panel lists every key an
// object holds under Local, empty or not: the property stays on the object as
// an empty field, one click away from a value again. ObjectListSetDetails
// deletes a key it is given null for (heart basic.applyDetailUpdates), and it
// refuses heart's internal keys (bundle.RequiredInternalRelations: name,
// description, type, ...), which the app's "Remove from object"
// (ObjectRelationDelete) would not. Those are refused here before anything is
// written, see checkRemovable.
//
// Both list RPCs answer success as soon as one object took the change and only
// log the others (detailservice ModifyDetailsList, SetDetailsList), so the
// answer says nothing about the rest: hence the read-back.
func (c *Client) ModifyDetailValues(ctx context.Context, spaceID string, objectIDs []string, ops []DetailOperation) (DetailCheck, error) {
	if len(objectIDs) == 0 {
		return DetailCheck{}, errors.New("object_ids is required")
	}
	if len(ops) == 0 {
		return DetailCheck{}, errors.New("operations is required")
	}
	// The RPC writes details straight into the object and heart validates the
	// key against the space index, which knows only the internal spelling. A
	// REST key reaches it as a relation that does not exist, and the whole call
	// fails with "object not found in space index" — for a set as much as for
	// an add, so the tool would be unusable for every property whose two
	// spellings differ.
	keys, err := c.loadRelationKeys(ctx, spaceID)
	if err != nil {
		return DetailCheck{}, err
	}
	// The values are rewritten below, and the caller's slice is not ours.
	ops = append([]DetailOperation(nil), ops...)
	prep := &filterPrep{c: c, ctx: ctx, spaceID: spaceID, keys: keys, options: map[string][]tagOption{}}
	modelOps := make([]*pb.RpcObjectListModifyDetailValuesRequestOperation, 0, len(ops))
	var removals []*model.Detail
	resolved := make([]string, len(ops))
	removed := map[string]bool{}
	for i, op := range ops {
		if strings.TrimSpace(op.PropertyKey) == "" {
			return DetailCheck{}, fmt.Errorf("operations[%d]: property_key is required", i)
		}
		// At least one, deliberately not exactly one. heart
		// (core/block/detailservice/service.go, ModifyDetailsList) gives every
		// combination a defined meaning: a non-nil Set wins outright and skips
		// Add/Remove, otherwise Add is applied and then Remove. add+remove in
		// one operation is therefore a working tag swap, not a mistake, and
		// rejecting it here would remove a feature rather than prevent a bug.
		if !op.HasAdd && !op.HasRemove && !op.HasSet {
			return DetailCheck{}, fmt.Errorf("operations[%d]: pass add, remove or set", i)
		}
		relationKey, err := keys.resolve(op.PropertyKey)
		if err != nil {
			return DetailCheck{}, fmt.Errorf("operations[%d]: %w", i, err)
		}
		resolved[i] = relationKey
		if err := prep.resolveTagOperation(relationKey, &op); err != nil {
			return DetailCheck{}, fmt.Errorf("operations[%d]: %w", i, err)
		}
		ops[i] = op
		if op.HasSet && op.Set == nil {
			if err := checkRemovable(op.PropertyKey, relationKey); err != nil {
				return DetailCheck{}, fmt.Errorf("operations[%d]: %w", i, err)
			}
			removals = append(removals, &model.Detail{Key: relationKey, Value: toProtoValue(nil)})
			removed[relationKey] = true
			continue
		}
		entry := &pb.RpcObjectListModifyDetailValuesRequestOperation{RelationKey: relationKey}
		if op.HasAdd {
			entry.Add = toProtoValue(op.Add)
		}
		if op.HasRemove {
			entry.Remove = toProtoValue(op.Remove)
		}
		if op.HasSet {
			entry.Set = toProtoValue(op.Set)
		}
		modelOps = append(modelOps, entry)
	}
	// The two RPCs run one after the other, so an order between a removal and
	// another operation on the same key would be lost.
	for i, op := range ops {
		if removed[resolved[i]] && !(op.HasSet && op.Set == nil) {
			return DetailCheck{}, fmt.Errorf("operations[%d]: %s is also removed (set null) in this call; null removes the property, so pass it alone", i, op.PropertyKey)
		}
	}

	if len(modelOps) > 0 {
		callCtx, cancel := c.contextWithAuth(ctx)
		resp, err := c.rpc.ObjectListModifyDetailValues(callCtx, &pb.RpcObjectListModifyDetailValuesRequest{
			ObjectIds: objectIDs, Operations: modelOps,
		})
		cancel()
		if err != nil {
			return DetailCheck{}, fmt.Errorf("gRPC ObjectListModifyDetailValues failed: %w", err)
		}
		if resp.Error != nil && resp.Error.Code != pb.RpcObjectListModifyDetailValuesResponseError_NULL {
			return DetailCheck{}, fmt.Errorf("ObjectListModifyDetailValues error (%s): %s", resp.Error.Code, resp.Error.Description)
		}
	}
	if len(removals) > 0 {
		callCtx, cancel := c.contextWithAuth(ctx)
		resp, err := c.rpc.ObjectListSetDetails(callCtx, &pb.RpcObjectListSetDetailsRequest{
			ObjectIds: objectIDs, Details: removals,
		})
		cancel()
		if err != nil {
			return DetailCheck{}, fmt.Errorf("gRPC ObjectListSetDetails failed: %w", err)
		}
		if resp.Error != nil && resp.Error.Code != pb.RpcObjectListSetDetailsResponseError_NULL {
			return DetailCheck{}, fmt.Errorf("ObjectListSetDetails error (%s): %s", resp.Error.Code, resp.Error.Description)
		}
	}
	return c.checkDetails(ctx, spaceID, objectIDs, detailExpectations(ops, resolved))
}

// checkRemovable refuses a null set on one of heart's internal keys. heart
// refuses it too (basic.validateUpdates: "deletion of internal relation is
// prohibited"), but only in the second of the two write RPCs, after the first
// has already written the call's other operations, and only for objects that
// hold the key: one that never had it takes the null as a no-op, which
// SetDetailsList counts as success. The answer then depended on the batch.
// Nothing in the API removes these keys: REST refuses null the same way, and
// the app's properties panel never offers name and description for removal
// (anytype-ts S.Record.getConflictRelations skips them). "" empties the value
// but keeps the key: REST then lists description as "", where an object that
// never had one lists nothing. That state cannot be restored.
// Only the keys in emptiable get the hint: heart refuses type outright, a
// boolean or date does not take "", and the rest are heart's own bookkeeping.
func checkRemovable(label, relationKey string) error {
	key := domain.RelationKey(relationKey)
	if !bundle.IsInternalRelation(key) {
		return nil
	}
	msg := fmt.Sprintf("%s is an internal property and cannot be removed (set null), here or through REST; nothing was changed", label)
	if emptiable[key] {
		msg += ". set \"\" empties it but keeps it on the object as \"\""
	}
	return errors.New(msg)
}

var emptiable = map[domain.RelationKey]bool{
	bundle.RelationKeyName: true, bundle.RelationKeyDescription: true,
	bundle.RelationKeyIconEmoji: true, bundle.RelationKeyIconImage: true,
}

// resolveTagOperation turns the tag names and keys of a select or multi-select
// operation into option ids. heart stores whatever string it gets: a key such
// as "done" lands in the object as it is, the app shows the property empty,
// and REST still reads it as the tag, because its tag cache is indexed by key
// as well as by id. The read-back would then confirm the key it was sent.
// Values to remove that are no option (a deleted tag still on the object) pass
// through when they are ids; taking them off does no harm.
func (p *filterPrep) resolveTagOperation(key string, op *DetailOperation) error {
	format, known := p.format(key)
	// System relations of these formats hold relation keys and markers such as
	// lastOpened (featuredRelations, spaceDashboardId), so only the others are
	// checked.
	if known && (format == model.RelationFormat_object || format == model.RelationFormat_file) &&
		!bundle.IsSystemRelation(domain.RelationKey(key)) {
		return p.checkObjectOperation(key, op)
	}
	if !known || (format != model.RelationFormat_tag && format != model.RelationFormat_status) {
		return nil
	}
	resolve := func(v any, removing bool) (any, error) {
		var list []any
		switch x := v.(type) {
		case nil:
			return nil, nil
		case string:
			if x == "" {
				return x, nil
			}
			list = []any{x}
		case []any:
			list = x
		default:
			return nil, fmt.Errorf("%s takes tag ids, names or keys, not %v", p.keys.describe(key), v)
		}
		keep := map[string]bool{}
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s takes tag ids, names or keys, not %v", p.keys.describe(key), item)
			}
			if removing && strings.HasPrefix(s, "bafy") {
				keep[s] = true
			}
		}
		ids, err := p.resolveTags(key, list, keep)
		if err != nil {
			return nil, err
		}
		if _, single := v.(string); single {
			return ids[0], nil
		}
		return ids, nil
	}
	var err error
	if op.HasSet {
		if op.Set, err = resolve(op.Set, false); err != nil {
			return err
		}
		if list, ok := op.Set.([]any); ok && format == model.RelationFormat_status && len(list) > 1 {
			return fmt.Errorf("%s is a select property and holds one tag, not %d", p.keys.describe(key), len(list))
		}
	}
	if op.HasAdd {
		if op.Add, err = resolve(op.Add, false); err != nil {
			return err
		}
	}
	if op.HasRemove {
		if op.Remove, err = resolve(op.Remove, true); err != nil {
			return err
		}
	}
	return nil
}

// checkObjectOperation refuses an object or file property value that is no
// id. heart stores an object name as readily as a tag key, the app shows a
// link to nothing, and the read-back confirms the name it was sent. Object ids
// start with bafy; the ids heart derives (participants, dates, type keys)
// start with an underscore. remove is left alone: taking off what is not
// there does no harm.
func (p *filterPrep) checkObjectOperation(key string, op *DetailOperation) error {
	check := func(v any) error {
		for _, item := range asList(v) {
			s, ok := item.(string)
			if !ok {
				return fmt.Errorf("%s takes object ids, not %v", p.keys.describe(key), item)
			}
			if s != "" && !strings.HasPrefix(s, "bafy") && !strings.HasPrefix(s, "_") {
				return fmt.Errorf("%s takes object ids (bafy..., from a search), not %q; a name is stored as it is and links to nothing", p.keys.describe(key), s)
			}
		}
		return nil
	}
	if op.HasSet {
		if err := check(op.Set); err != nil {
			return err
		}
	}
	if op.HasAdd {
		return check(op.Add)
	}
	return nil
}
