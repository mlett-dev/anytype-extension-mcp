package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/mlett-dev/anytype-extension-mcp/anytypefiles"
)

func (s *mcpServer) toolListObjectsCompact(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	listID, err := requiredString(args, "list_id")
	if err != nil {
		return nil, err
	}
	viewID, err := requiredString(args, "view_id")
	if err != nil {
		return nil, err
	}

	offset := optionalInt(args, "offset", 0)
	if offset < 0 {
		return nil, fmt.Errorf("offset must be >= 0")
	}
	limit := optionalInt(args, "limit", 50)
	if limit <= 0 {
		limit = 50
	}

	query := url.Values{}
	query.Set("offset", strconv.Itoa(offset))
	query.Set("limit", strconv.Itoa(limit))
	if err := addFiltersQuery(query, args); err != nil {
		return nil, err
	}

	payload, err := s.anytypeAPIRequest(http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/lists/"+url.PathEscape(listID)+"/views/"+url.PathEscape(viewID)+"/objects", query, nil)
	if err != nil {
		return nil, err
	}
	opts := parseCompactOptions(args)

	rawData, _ := payload["data"].([]any)
	objects := make([]map[string]any, 0, len(rawData))
	for _, raw := range rawData {
		obj, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		objects = append(objects, compactListObject(obj, opts))
	}
	s.addEmptyKeys(spaceID, rawData, objects, opts)

	out := map[string]any{
		"space_id":            spaceID,
		"list_id":             listID,
		"view_id":             viewID,
		"offset":              offset,
		"limit":               limit,
		"count":               len(objects),
		"objects":             objects,
		"api_base_url":        s.cfg.apiBaseURL,
		"api_version":         s.cfg.apiVersion,
		"properties_included": opts.includeProperties,
	}
	copyIfPresent(out, payload, "pagination")
	copyIfPresent(out, payload, "total")
	copyIfPresent(out, payload, "has_more")
	s.capList(out, "objects", offset)
	return out, nil
}

func (s *mcpServer) toolObjectGetCompact(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	objectID, err := requiredString(args, "object_id")
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	if format := optionalString(args, "format"); format != "" {
		query.Set("format", format)
	}

	payload, err := s.anytypeAPIRequest(http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/objects/"+url.PathEscape(objectID), query, nil)
	if err != nil {
		return nil, err
	}
	obj, err := objectFromPayload(payload, "object")
	if err != nil {
		return nil, err
	}
	opts := parseCompactOptions(args)
	compact := compactListObject(obj, opts)
	s.addEmptyKeys(spaceID, []any{obj}, []map[string]any{compact}, opts)
	return map[string]any{
		"space_id":     spaceID,
		"object_id":    objectID,
		"object":       compact,
		"api_base_url": s.cfg.apiBaseURL,
		"api_version":  s.cfg.apiVersion,
	}, nil
}

func (s *mcpServer) toolObjectsGetCompactMany(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	objectIDs := optionalStringSlice(args, "object_ids")
	if len(objectIDs) == 0 {
		return nil, fmt.Errorf("object_ids is required")
	}

	query := url.Values{}
	if format := optionalString(args, "format"); format != "" {
		query.Set("format", format)
	}

	opts := parseCompactOptions(args)
	stopOnError := optionalBool(args, "stop_on_error", false)
	results := make([]map[string]any, 0, len(objectIDs))
	okCount := 0
	errorCount := 0
	var raws []any
	var compacts []map[string]any

	for i, objectID := range objectIDs {
		payload, err := s.anytypeAPIRequest(http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/objects/"+url.PathEscape(objectID), query, nil)
		if err != nil {
			results = append(results, map[string]any{
				"index":     i,
				"object_id": objectID,
				"error":     err.Error(),
			})
			errorCount++
			if stopOnError {
				break
			}
			continue
		}
		obj, err := objectFromPayload(payload, "object")
		if err != nil {
			results = append(results, map[string]any{
				"index":     i,
				"object_id": objectID,
				"error":     err.Error(),
			})
			errorCount++
			if stopOnError {
				break
			}
			continue
		}
		compact := compactListObject(obj, opts)
		raws = append(raws, obj)
		compacts = append(compacts, compact)
		results = append(results, map[string]any{
			"index":     i,
			"object_id": objectID,
			"object":    compact,
		})
		okCount++
	}
	s.addEmptyKeys(spaceID, raws, compacts, opts)

	return map[string]any{
		"space_id":            spaceID,
		"total":               len(objectIDs),
		"ok_count":            okCount,
		"error_count":         errorCount,
		"objects":             results,
		"api_base_url":        s.cfg.apiBaseURL,
		"api_version":         s.cfg.apiVersion,
		"properties_included": opts.includeProperties,
	}, nil
}

func (s *mcpServer) toolObjectsCreateCompactMany(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	rawItems, ok := args["items"]
	if !ok || rawItems == nil {
		return nil, fmt.Errorf("items is required")
	}
	itemMaps, err := asObjectSlice(rawItems)
	if err != nil {
		return nil, fmt.Errorf("items: %w", err)
	}

	opts := parseCompactOptions(args)
	stopOnError := optionalBool(args, "stop_on_error", false)
	results := make([]map[string]any, 0, len(itemMaps))
	okCount := 0
	errorCount := 0

	tags := s.newLinkTagResolver(spaceID)
	defer tags.close()
	for i, item := range itemMaps {
		if _, ok := item["quality_context"]; !ok {
			if c, ok := args["quality_context"]; ok {
				item["quality_context"] = c
			}
		}
		body, err := createObjectRequestBody(item)
		if err == nil {
			err = tags.resolveBodyTags(body)
		}
		if err != nil {
			entry := qualityErrorPayload(err)
			entry["index"] = i
			entry["error"] = err.Error()
			results = append(results, entry)
			errorCount++
			if stopOnError {
				break
			}
			continue
		}

		payload, err := s.qualityCreate(spaceID, body, item)
		if err != nil {
			entry := qualityErrorPayload(err)
			entry["index"] = i
			entry["error"] = err.Error()
			results = append(results, entry)
			errorCount++
			if stopOnError {
				break
			}
			continue
		}
		obj, err := objectFromPayload(payload, "object")
		if err != nil {
			entry := qualityErrorPayload(err)
			entry["index"] = i
			entry["error"] = err.Error()
			results = append(results, entry)
			errorCount++
			if stopOnError {
				break
			}
			continue
		}

		objectID := stringValue(obj["id"])
		// Creation is not exempt from the precedence problem. A fresh object has
		// no icon to compete with, but a template does: heart merges these
		// details onto the template's state and iconEmoji is not among the keys
		// the template loses, so a template emoji should outlive the icon passed
		// here. That last step is read from heart's source, not measured — see
		// the note in livetest/suites/11_icons.py.
		q := obj["quality"]
		obj, iconOK, iconNote := s.applyIcon(s.objectIconTarget(spaceID, objectID), requestedIconFormat(item), obj)
		obj["quality"] = q
		entry := map[string]any{
			"index":     i,
			"object_id": objectID,
			"created":   true,
			"object":    compactListObject(obj, opts),
		}
		carryQuality(entry, obj)
		for key, value := range iconFields(iconNote, iconOK) {
			entry[key] = value
		}
		// The object exists either way, so "created" stays true — but an icon
		// that never took still makes this entry a failure to report.
		if !iconOK || !qualityOK(obj) {
			entry["error"] = qualityWriteFailure(obj, iconNote)
			errorCount++
		} else {
			okCount++
		}
		results = append(results, entry)
		if (!iconOK || !qualityOK(obj)) && stopOnError {
			break
		}
	}

	return map[string]any{
		"space_id":            spaceID,
		"total":               len(itemMaps),
		"ok_count":            okCount,
		"error_count":         errorCount,
		"objects":             results,
		"api_base_url":        s.cfg.apiBaseURL,
		"api_version":         s.cfg.apiVersion,
		"properties_included": opts.includeProperties,
	}, nil
}

func (s *mcpServer) toolObjectUpdateCompact(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	objectID, err := requiredString(args, "object_id")
	if err != nil {
		return nil, err
	}

	body, err := updateObjectRequestBody(args)
	if err != nil {
		return nil, err
	}
	tags := s.newLinkTagResolver(spaceID)
	defer tags.close()
	if err := tags.resolveBodyTags(body); err != nil {
		return nil, err
	}
	obj, iconOK, iconNote, err := s.patchObject(spaceID, objectID, args, body)
	if err != nil {
		return nil, err
	}
	opts := parseCompactOptions(args)
	result := map[string]any{
		"space_id":     spaceID,
		"object_id":    objectID,
		"updated":      iconOK && qualityOK(obj),
		"object":       compactListObject(obj, opts),
		"api_base_url": s.cfg.apiBaseURL,
		"api_version":  s.cfg.apiVersion,
	}
	carryQuality(result, obj)
	if !qualityOK(obj) {
		result["error"] = qualityWriteFailure(obj, iconNote)
	}
	for key, value := range iconFields(iconNote, iconOK) {
		result[key] = value
	}
	return result, nil
}

func (s *mcpServer) toolObjectsUpdateCompactMany(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	rawItems, ok := args["items"]
	if !ok || rawItems == nil {
		return nil, fmt.Errorf("items is required")
	}
	itemMaps, err := asObjectSlice(rawItems)
	if err != nil {
		return nil, fmt.Errorf("items: %w", err)
	}

	opts := parseCompactOptions(args)
	stopOnError := optionalBool(args, "stop_on_error", false)
	results := make([]map[string]any, 0, len(itemMaps))
	okCount := 0
	errorCount := 0

	tags := s.newLinkTagResolver(spaceID)
	defer tags.close()
	for i, item := range itemMaps {
		if _, ok := item["quality_context"]; !ok {
			if c, ok := args["quality_context"]; ok {
				item["quality_context"] = c
			}
		}
		objectID, err := requiredString(item, "object_id")
		if err != nil {
			entry := qualityErrorPayload(err)
			entry["index"] = i
			entry["error"] = err.Error()
			results = append(results, entry)
			errorCount++
			if stopOnError {
				break
			}
			continue
		}

		body, err := updateObjectRequestBody(item)
		if err == nil {
			err = tags.resolveBodyTags(body)
		}
		if err != nil {
			entry := qualityErrorPayload(err)
			entry["index"] = i
			entry["object_id"] = objectID
			entry["error"] = err.Error()
			results = append(results, entry)
			errorCount++
			if stopOnError {
				break
			}
			continue
		}
		obj, iconOK, iconNote, err := s.patchObject(spaceID, objectID, item, body)
		if err != nil {
			entry := qualityErrorPayload(err)
			entry["index"] = i
			entry["object_id"] = objectID
			entry["error"] = err.Error()
			results = append(results, entry)
			errorCount++
			if stopOnError {
				break
			}
			continue
		}
		entry := map[string]any{
			"index":     i,
			"object_id": objectID,
			"updated":   iconOK && qualityOK(obj),
			"object":    compactListObject(obj, opts),
		}
		carryQuality(entry, obj)
		for key, value := range iconFields(iconNote, iconOK) {
			entry[key] = value
		}
		// An entry whose icon never took is a failed update, not a partial one:
		// counting it as ok is exactly the false success this check exists for.
		if !iconOK || !qualityOK(obj) {
			entry["error"] = qualityWriteFailure(obj, iconNote)
			errorCount++
		} else {
			okCount++
		}
		results = append(results, entry)
		if (!iconOK || !qualityOK(obj)) && stopOnError {
			break
		}
	}

	return map[string]any{
		"space_id":            spaceID,
		"total":               len(itemMaps),
		"ok_count":            okCount,
		"error_count":         errorCount,
		"objects":             results,
		"api_base_url":        s.cfg.apiBaseURL,
		"api_version":         s.cfg.apiVersion,
		"properties_included": opts.includeProperties,
	}, nil
}

func createObjectRequestBody(args map[string]any) (map[string]any, error) {
	if _, err := requiredString(args, "type_key"); err != nil {
		return nil, err
	}
	if err := validatePropertyLinks(args["properties"]); err != nil {
		return nil, err
	}
	body := map[string]any{}
	for _, key := range []string{"body", "icon", "name", "properties", "template_id", "type_key"} {
		if value, ok := args[key]; ok {
			body[key] = value
		}
	}
	// A new object has no icon to remove.
	if iconRemoval(args) {
		delete(body, "icon")
	}
	return body, nil
}

// patchObject sends an update and makes its icon part hold: the requested icon
// alone, or no icon at all when the call removes it (REST refuses an empty
// built-in icon, so removal goes over gRPC). It returns the object as it stands
// afterwards.
func (s *mcpServer) patchObjectUnchecked(spaceID, objectID string, args, body map[string]any) (map[string]any, bool, string, error) {
	removal := iconRemoval(args)
	if removal {
		delete(body, "icon")
	}
	if len(body) == 0 && !removal {
		return nil, false, "", fmt.Errorf("at least one update field is required: icon, markdown, name, properties, type_key")
	}
	target := s.objectIconTarget(spaceID, objectID)
	var obj map[string]any
	if len(body) > 0 {
		payload, err := s.anytypeAPIRequest(http.MethodPatch, "/v1/spaces/"+url.PathEscape(spaceID)+"/objects/"+url.PathEscape(objectID), nil, body)
		if err != nil {
			return nil, false, "", err
		}
		if obj, err = objectFromPayload(payload, "object"); err != nil {
			return nil, false, "", err
		}
	}
	if !removal {
		obj, ok, note := s.applyIcon(target, requestedIconFormat(args), obj)
		if err := s.ensureExactIcon(spaceID, objectID, args); err != nil {
			return obj, false, "requested icon could not be verified: " + err.Error(), nil
		}
		return obj, ok, note, nil
	}
	ok, note := s.removeIcon(spaceID, objectID)
	fresh, err := target.reread()
	if err != nil {
		if obj == nil {
			return nil, false, "", err
		}
		return obj, ok, note, nil
	}
	return fresh, ok, note, nil
}

func updateObjectRequestBody(args map[string]any) (map[string]any, error) {
	if err := validatePropertyLinks(args["properties"]); err != nil {
		return nil, err
	}
	body := map[string]any{}
	for _, key := range []string{"icon", "markdown", "name", "properties", "type_key"} {
		if value, ok := args[key]; ok {
			body[key] = value
		}
	}
	return body, nil
}

func (s *mcpServer) toolSearchCompact(args map[string]any, requireSpace bool) (map[string]any, error) {
	offset, limit, err := paginationArgs(args, 50)
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	query.Set("offset", strconv.Itoa(offset))
	query.Set("limit", strconv.Itoa(limit))

	body := map[string]any{}
	for _, key := range []string{"query", "sort", "types"} {
		if value, ok := args[key]; ok && value != nil {
			body[key] = value
		}
	}
	path := "/v1/search"
	spaceID := optionalString(args, "space_id")
	if requireSpace {
		var err error
		spaceID, err = requiredString(args, "space_id")
		if err != nil {
			return nil, err
		}
		path = "/v1/spaces/" + url.PathEscape(spaceID) + "/search"
	} else if spaceID != "" {
		path = "/v1/spaces/" + url.PathEscape(spaceID) + "/search"
	}

	// An empty list is how models often send "no filter"; it must not switch
	// the file search off.
	if types, ok := body["types"].([]any); ok && len(types) == 0 {
		delete(body, "types")
	}
	var payload map[string]any
	if _, typed := body["types"]; typed || !optionalBool(args, "include_files", true) {
		payload, err = s.anytypeAPIRequest(http.MethodPost, path, query, body)
	} else {
		payload, err = s.searchObjectsThenFiles(path, offset, limit, body)
	}
	if err != nil {
		return nil, err
	}
	opts := parseCompactOptions(args)
	out := compactPaginatedObjectsPayload(payload, opts, map[string]any{
		"space_id":     spaceID,
		"offset":       offset,
		"limit":        limit,
		"scope":        map[bool]string{true: "space", false: "global"}[spaceID != ""],
		"api_base_url": s.cfg.apiBaseURL,
		"api_version":  s.cfg.apiVersion,
	})
	rawData, _ := payload["data"].([]any)
	objects, _ := out["objects"].([]map[string]any)
	s.addEmptyKeys(spaceID, rawData, objects, opts)
	if len(objects) == 0 && offset == 0 && optionalString(args, "query") != "" {
		out["hint"] = "search skips the Bin; list-archived with query looks there"
	}
	s.capList(out, "objects", offset)
	return out, nil
}

// fileTypeKeys are the types whose objects Anytype's search leaves out unless
// one of them is requested (PDFs are of type file).
var fileTypeKeys = []string{"file", "image", "video", "audio"}

// searchObjectsThenFiles searches without a type filter the way the GUI does:
// Anytype's REST search excludes file objects unless a file type is
// requested, so an image searched by its name is not found. A second search
// over fileTypeKeys continues the page after the other objects, and the
// pagination covers both.
func (s *mcpServer) searchObjectsThenFiles(path string, offset, limit int, body map[string]any) (map[string]any, error) {
	search := func(offset, limit int, types []string) ([]any, int, error) {
		query := url.Values{}
		query.Set("offset", strconv.Itoa(offset))
		query.Set("limit", strconv.Itoa(limit))
		request := map[string]any{}
		for key, value := range body {
			request[key] = value
		}
		if types != nil {
			request["types"] = types
		}
		payload, err := s.anytypeAPIRequest(http.MethodPost, path, query, request)
		if err != nil {
			return nil, 0, err
		}
		data, _ := payload["data"].([]any)
		pagination, _ := payload["pagination"].(map[string]any)
		total, _ := pagination["total"].(float64)
		return data, int(total), nil
	}
	objects, objectTotal, err := search(offset, limit, nil)
	if err != nil {
		return nil, err
	}
	// Asked for even when the page is full, for the total.
	remaining := limit - len(objects)
	files, fileTotal, err := search(max(0, offset-objectTotal), max(remaining, 1), fileTypeKeys)
	if err != nil {
		return nil, err
	}
	files = files[:min(len(files), max(remaining, 0))]
	merged := append(objects, files...)
	total := objectTotal + fileTotal
	return map[string]any{
		"data": merged,
		"pagination": map[string]any{
			"total": total, "offset": offset, "limit": limit,
			"has_more": offset+len(merged) < total,
		},
	}, nil
}

func (s *mcpServer) toolSpaceObjectsCompact(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	offset, limit, err := paginationArgs(args, 50)
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	query.Set("offset", strconv.Itoa(offset))
	query.Set("limit", strconv.Itoa(limit))
	if err := addFiltersQuery(query, args); err != nil {
		return nil, err
	}

	payload, err := s.anytypeAPIRequest(http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/objects", query, nil)
	if err != nil {
		return nil, err
	}
	opts := parseCompactOptions(args)
	out := compactPaginatedObjectsPayload(payload, opts, map[string]any{
		"space_id":     spaceID,
		"offset":       offset,
		"limit":        limit,
		"api_base_url": s.cfg.apiBaseURL,
		"api_version":  s.cfg.apiVersion,
	})
	rawData, _ := payload["data"].([]any)
	objects, _ := out["objects"].([]map[string]any)
	s.addEmptyKeys(spaceID, rawData, objects, opts)
	s.capList(out, "objects", offset)
	return out, nil
}

func (s *mcpServer) toolListTypesCompact(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	offset, limit, err := paginationArgs(args, 50)
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	query.Set("offset", strconv.Itoa(offset))
	query.Set("limit", strconv.Itoa(limit))
	if err := addFiltersQuery(query, args); err != nil {
		return nil, err
	}

	payload, err := s.anytypeAPIRequest(http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/types", query, nil)
	if err != nil {
		return nil, err
	}
	opts := parseTypeCompactOptions(args)
	rawData, _ := payload["data"].([]any)
	typeObjs := make([]map[string]any, 0, len(rawData))
	for _, raw := range rawData {
		if typeObj, ok := raw.(map[string]any); ok {
			typeObjs = append(typeObjs, typeObj)
		}
	}
	if opts.includeIcon {
		s.fillTypeImageIcons(spaceID, typeObjs)
	}
	types := make([]map[string]any, 0, len(typeObjs))
	for _, typeObj := range typeObjs {
		types = append(types, compactTypeDefinition(typeObj, opts))
	}

	out := map[string]any{
		"space_id":            spaceID,
		"offset":              offset,
		"limit":               limit,
		"count":               len(types),
		"types":               types,
		"api_base_url":        s.cfg.apiBaseURL,
		"api_version":         s.cfg.apiVersion,
		"properties_included": opts.includeProperties,
	}
	copyIfPresent(out, payload, "pagination")
	copyIfPresent(out, payload, "total")
	copyIfPresent(out, payload, "has_more")
	return out, nil
}

func (s *mcpServer) toolGetTypeCompact(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	typeID, err := requiredString(args, "type_id")
	if err != nil {
		return nil, err
	}

	payload, err := s.anytypeAPIRequest(http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/types/"+url.PathEscape(typeID), nil, nil)
	if err != nil {
		return nil, err
	}
	typeObj, err := objectFromPayload(payload, "type")
	if err != nil {
		return nil, err
	}
	opts := parseTypeCompactOptions(args)
	// A type's properties ARE its definition, and there are only a handful of
	// them, so fetching one type and getting no properties back is nearly
	// useless. They default to on here; list-types-compact keeps them opt-in
	// because that response multiplies them by the number of types.
	if _, explicit := args["include_properties"]; !explicit {
		opts.includeProperties = true
	}
	if opts.includeIcon {
		s.fillTypeImageIcons(spaceID, []map[string]any{typeObj})
	}
	return map[string]any{
		"space_id":     spaceID,
		"type_id":      typeID,
		"type":         compactTypeDefinition(typeObj, opts),
		"api_base_url": s.cfg.apiBaseURL,
		"api_version":  s.cfg.apiVersion,
	}, nil
}

func (s *mcpServer) toolGetListViewsCompact(args map[string]any) (map[string]any, error) {
	spaceID, err := requiredString(args, "space_id")
	if err != nil {
		return nil, err
	}
	listID, err := requiredString(args, "list_id")
	if err != nil {
		return nil, err
	}
	offset, limit, err := paginationArgs(args, 50)
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	query.Set("offset", strconv.Itoa(offset))
	query.Set("limit", strconv.Itoa(limit))

	payload, err := s.anytypeAPIRequest(http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/lists/"+url.PathEscape(listID)+"/views", query, nil)
	if err != nil {
		return nil, err
	}
	opts := parseViewCompactOptions(args)
	rawData, _ := payload["data"].([]any)
	views := make([]map[string]any, 0, len(rawData))
	for _, raw := range rawData {
		view, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		views = append(views, compactViewDefinition(view, opts))
	}

	out := map[string]any{
		"space_id":      spaceID,
		"list_id":       listID,
		"offset":        offset,
		"limit":         limit,
		"count":         len(views),
		"views":         views,
		"api_base_url":  s.cfg.apiBaseURL,
		"api_version":   s.cfg.apiVersion,
		"filters_shown": opts.includeFilters,
		"sorts_shown":   opts.includeSorts,
	}
	copyIfPresent(out, payload, "pagination")
	copyIfPresent(out, payload, "total")
	copyIfPresent(out, payload, "has_more")
	return out, nil
}

type compactOptions struct {
	fields            map[string]bool
	propertyKeys      map[string]bool
	includeProperties bool
	includeType       bool
	includeIcon       bool
	maxProperties     int
	maxStringLength   int
}

type typeCompactOptions struct {
	fields            map[string]bool
	propertyKeys      map[string]bool
	includeProperties bool
	includeIcon       bool
	maxProperties     int
	maxStringLength   int
}

type viewCompactOptions struct {
	fields          map[string]bool
	includeFilters  bool
	includeSorts    bool
	maxFilters      int
	maxSorts        int
	maxStringLength int
}

func parseCompactOptions(args map[string]any) compactOptions {
	fields := asStringSet(optionalStringSlice(args, "fields"))
	if len(fields) == 0 {
		fields = asStringSet([]string{"id", "name", "snippet", "layout", "archived", "space_id", "object"})
	}
	propertyKeys := asStringSet(optionalStringSlice(args, "property_keys"))
	maxProperties := optionalInt(args, "max_properties", 20)
	if maxProperties < 0 {
		maxProperties = 0
	}
	maxStringLength := optionalInt(args, "max_string_length", 500)
	if maxStringLength < 0 {
		maxStringLength = 0
	}
	return compactOptions{
		fields:            fields,
		propertyKeys:      propertyKeys,
		includeProperties: optionalBool(args, "include_properties", false) || len(propertyKeys) > 0 || fields["properties"],
		includeType:       optionalBool(args, "include_type", false) || fields["type"],
		includeIcon:       optionalBool(args, "include_icon", false) || fields["icon"],
		maxProperties:     maxProperties,
		maxStringLength:   maxStringLength,
	}
}

func parseTypeCompactOptions(args map[string]any) typeCompactOptions {
	fields := asStringSet(optionalStringSlice(args, "fields"))
	if len(fields) == 0 {
		fields = asStringSet([]string{"id", "key", "name", "plural_name", "layout", "archived", "object"})
	}
	propertyKeys := asStringSet(optionalStringSlice(args, "property_keys"))
	maxProperties := optionalInt(args, "max_properties", 20)
	if maxProperties < 0 {
		maxProperties = 0
	}
	maxStringLength := optionalInt(args, "max_string_length", 500)
	if maxStringLength < 0 {
		maxStringLength = 0
	}
	return typeCompactOptions{
		fields:            fields,
		propertyKeys:      propertyKeys,
		includeProperties: optionalBool(args, "include_properties", false) || len(propertyKeys) > 0 || fields["properties"],
		includeIcon:       optionalBool(args, "include_icon", false) || fields["icon"],
		maxProperties:     maxProperties,
		maxStringLength:   maxStringLength,
	}
}

func parseViewCompactOptions(args map[string]any) viewCompactOptions {
	fields := asStringSet(optionalStringSlice(args, "fields"))
	if len(fields) == 0 {
		fields = asStringSet([]string{"id", "name", "layout"})
	}
	maxFilters := optionalInt(args, "max_filters", 20)
	if maxFilters < 0 {
		maxFilters = 0
	}
	maxSorts := optionalInt(args, "max_sorts", 20)
	if maxSorts < 0 {
		maxSorts = 0
	}
	maxStringLength := optionalInt(args, "max_string_length", 500)
	if maxStringLength < 0 {
		maxStringLength = 0
	}
	return viewCompactOptions{
		fields:          fields,
		includeFilters:  optionalBool(args, "include_filters", false) || fields["filters"],
		includeSorts:    optionalBool(args, "include_sorts", false) || fields["sorts"],
		maxFilters:      maxFilters,
		maxSorts:        maxSorts,
		maxStringLength: maxStringLength,
	}
}

func compactListObject(obj map[string]any, opts compactOptions) map[string]any {
	out := make(map[string]any, len(opts.fields)+3)
	for field := range opts.fields {
		if field == "properties" || field == "type" || field == "icon" {
			continue
		}
		copyIfPresent(out, obj, field)
	}
	if opts.includeIcon {
		copyIfPresent(out, obj, "icon")
	}
	if opts.includeType {
		if typeObj, ok := obj["type"].(map[string]any); ok {
			out["type"] = compactTypeObject(typeObj, opts.maxStringLength)
		} else if value, ok := obj["type"]; ok {
			out["type"] = truncateAny(value, opts.maxStringLength)
		}
	}
	if opts.includeProperties {
		out["properties"] = compactProperties(obj["properties"], opts.propertyKeys, opts.maxProperties, opts.maxStringLength)
	}
	return truncateAny(out, opts.maxStringLength).(map[string]any)
}

func compactTypeDefinition(typeObj map[string]any, opts typeCompactOptions) map[string]any {
	out := make(map[string]any, len(opts.fields)+2)
	for field := range opts.fields {
		if field == "properties" || field == "icon" {
			continue
		}
		copyIfPresent(out, typeObj, field)
	}
	if opts.includeIcon {
		copyIfPresent(out, typeObj, "icon")
	}
	if opts.includeProperties {
		out["properties"] = compactPropertyDefinitions(typeObj["properties"], opts.propertyKeys, opts.maxProperties, opts.maxStringLength)
	}
	return truncateAny(out, opts.maxStringLength).(map[string]any)
}

func compactViewDefinition(view map[string]any, opts viewCompactOptions) map[string]any {
	out := make(map[string]any, len(opts.fields)+2)
	for field := range opts.fields {
		if field == "filters" || field == "sorts" {
			continue
		}
		copyIfPresent(out, view, field)
	}
	if opts.includeFilters {
		out["filters"] = compactArray(view["filters"], opts.maxFilters, opts.maxStringLength)
	}
	if opts.includeSorts {
		out["sorts"] = compactArray(view["sorts"], opts.maxSorts, opts.maxStringLength)
	}
	return truncateAny(out, opts.maxStringLength).(map[string]any)
}

func compactArray(raw any, limit int, maxStringLength int) []any {
	values, ok := raw.([]any)
	if !ok {
		return []any{}
	}
	if limit <= 0 || len(values) == 0 {
		return []any{}
	}
	if len(values) > limit {
		values = values[:limit]
	}
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, truncateAny(value, maxStringLength))
	}
	return out
}

// anytypeAPIRequest returns the response as an object. A few endpoints answer
// with a bare JSON string instead (the list add/remove endpoints reply e.g.
// "Objects added successfully"), so non-object responses are wrapped under
// "result" rather than failing to decode.
func (s *mcpServer) anytypeAPIRequest(method string, path string, query url.Values, body any) (map[string]any, error) {
	raw, err := s.anytypeAPIRequestAny(method, path, query, body)
	if err != nil {
		return nil, err
	}
	if obj, ok := raw.(map[string]any); ok {
		return obj, nil
	}
	return map[string]any{"result": raw}, nil
}

func (s *mcpServer) anytypeAPIRequestAny(method string, path string, query url.Values, body any) (any, error) {
	if s.cfg.apiKey == "" {
		return nil, fmt.Errorf("ANYTYPE_API_KEY is required for compact Anytype REST tools")
	}

	endpoint, err := url.Parse(strings.TrimRight(s.cfg.apiBaseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("invalid ANYTYPE_API_BASE_URL: %w", err)
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + path
	if query != nil {
		endpoint.RawQuery = query.Encode()
	}

	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to encode Anytype API request body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.apiKey)
	req.Header.Set("Anytype-Version", s.cfg.apiVersion)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, 64*1024*1024)
	var payload any
	if err := json.NewDecoder(limited).Decode(&payload); err != nil {
		return nil, fmt.Errorf("failed to decode Anytype API response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Anytype API returned %s: %s", resp.Status, compactJSON(payload, 2000))
	}
	return payload, nil
}

func objectFromPayload(payload map[string]any, key string) (map[string]any, error) {
	obj, ok := payload[key].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("Anytype API response did not contain %q object", key)
	}
	return obj, nil
}

// addEmptyKeys adds empty_keys to each object whose properties were asked
// for: the properties it holds with no value (null, "", []) that REST left
// out, though the app's properties panel shows them. raws and objects are in
// the same order, as the compact builders keep it. Best effort: without gRPC
// the field is simply missing.
func (s *mcpServer) addEmptyKeys(spaceID string, raws []any, objects []map[string]any, opts compactOptions) {
	if !opts.includeProperties || len(objects) == 0 {
		return
	}
	type entry struct {
		raw     map[string]any
		compact map[string]any
	}
	bySpace := map[string][]entry{}
	i := 0
	for _, raw := range raws {
		obj, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if i >= len(objects) {
			break
		}
		space := spaceID
		if space == "" {
			space = stringValue(obj["space_id"])
		}
		if space != "" && stringValue(obj["id"]) != "" {
			bySpace[space] = append(bySpace[space], entry{obj, objects[i]})
		}
		i++
	}
	if len(bySpace) == 0 {
		return
	}
	client, err := s.grpcClient()
	if err != nil {
		return
	}
	defer client.Close()
	for space, entries := range bySpace {
		ids := make([]string, 0, len(entries))
		for _, e := range entries {
			ids = append(ids, stringValue(e.raw["id"]))
		}
		empty, err := client.EmptyKeys(context.Background(), space, ids)
		if err != nil {
			continue
		}
		for _, e := range entries {
			shown := map[string]bool{}
			for _, p := range normalizeRawProperties(e.raw["properties"]) {
				if prop, ok := p.(map[string]any); ok {
					shown[stringValue(prop["key"])] = true
				}
			}
			var keys []string
			for _, k := range empty[stringValue(e.raw["id"])] {
				if shown[k.Key] || shown[k.Internal] {
					continue
				}
				if len(opts.propertyKeys) > 0 && !propertyMatches(map[string]any{"key": k.Key, "id": k.Internal, "name": k.Name}, opts.propertyKeys) {
					continue
				}
				keys = append(keys, k.Key)
			}
			if len(keys) > 0 {
				e.compact["empty_keys"] = keys
			}
		}
	}
}

func compactPaginatedObjectsPayload(payload map[string]any, opts compactOptions, base map[string]any) map[string]any {
	rawData, _ := payload["data"].([]any)
	objects := make([]map[string]any, 0, len(rawData))
	for _, raw := range rawData {
		obj, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		objects = append(objects, compactListObject(obj, opts))
	}

	out := map[string]any{
		"count":               len(objects),
		"objects":             objects,
		"properties_included": opts.includeProperties,
	}
	for key, value := range base {
		if value != "" {
			out[key] = value
		}
	}
	copyIfPresent(out, payload, "pagination")
	copyIfPresent(out, payload, "total")
	copyIfPresent(out, payload, "has_more")
	return out
}

func paginationArgs(args map[string]any, defaultLimit int) (int, int, error) {
	offset := optionalInt(args, "offset", 0)
	if offset < 0 {
		return 0, 0, fmt.Errorf("offset must be >= 0")
	}
	limit := optionalInt(args, "limit", defaultLimit)
	if limit <= 0 {
		limit = defaultLimit
	}
	return offset, limit, nil
}

func addFiltersQuery(query url.Values, args map[string]any) error {
	rawFilters, ok := args["filters"]
	if !ok || rawFilters == nil {
		return nil
	}
	filterMap, ok := rawFilters.(map[string]any)
	if !ok {
		return fmt.Errorf("filters must be an object")
	}
	for key, raw := range filterMap {
		key = strings.TrimSpace(key)
		if key == "" || raw == nil {
			continue
		}
		addQueryValue(query, key, raw)
	}
	return nil
}

// withOverrides replaces individual entries of an already-built input schema.
//
// The compact*ToolSchema helpers are shared by several tools so that the common
// options stay worded identically. Where one tool genuinely differs — a default
// that is right for it and wrong for its neighbour — the entry is overridden
// here rather than by forking the helper, which would let the shared wording
// drift apart.
func withOverrides(schema map[string]any, overrides map[string]any) map[string]any {
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return schema
	}
	for key, value := range overrides {
		props[key] = value
	}
	return schema
}

func compactObjectToolSchema(required []string, properties map[string]any) map[string]any {
	for key, value := range compactOptionSchemaProperties() {
		properties[key] = value
	}
	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             required,
		"additionalProperties": false,
	}
}

func compactTypeToolSchema(required []string, properties map[string]any) map[string]any {
	for key, value := range compactTypeOptionSchemaProperties() {
		properties[key] = value
	}
	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             required,
		"additionalProperties": false,
	}
}

func compactViewToolSchema(required []string, properties map[string]any) map[string]any {
	for key, value := range compactViewOptionSchemaProperties() {
		properties[key] = value
	}
	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             required,
		"additionalProperties": false,
	}
}

func propertyLinkValueSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": propertyLinkValueDescription,
		"properties": map[string]any{
			"key": map[string]any{
				"type":        "string",
				"description": "Property key, property ID, or linked property name accepted by Anytype. Prefer the technical key from get-type-compact.",
			},
			"text": map[string]any{
				"type":        "string",
				"description": "Text property value.",
			},
			"number": map[string]any{
				"type":        "number",
				"description": "Number property value.",
			},
			"select": map[string]any{
				"type":        "string",
				"description": "Tag id, key or name.",
			},
			"multi_select": map[string]any{
				"type":        "array",
				"description": "Tag ids, keys or names. Use [] to clear.",
				"items":       map[string]any{"type": "string"},
				"uniqueItems": false,
			},
			"date": map[string]any{
				"type":        "string",
				"description": "Date value, either RFC3339 datetime or YYYY-MM-DD.",
			},
			"files": map[string]any{
				"type":        "array",
				"description": "File object IDs. Use [] to clear file attachments.",
				"items":       map[string]any{"type": "string"},
				"uniqueItems": false,
			},
			"checkbox": map[string]any{
				"type":        "boolean",
				"description": "Checkbox property value.",
			},
			"url": map[string]any{
				"type":        "string",
				"description": "URL property value.",
			},
			"email": map[string]any{
				"type":        "string",
				"description": "Email property value.",
			},
			"phone": map[string]any{
				"type":        "string",
				"description": "Phone property value.",
			},
			"objects": map[string]any{
				"type":        "array",
				"description": "Related object IDs for object/relation properties. Use [] to clear links.",
				"items":       map[string]any{"type": "string"},
				"uniqueItems": false,
			},
		},
		"required":             []string{"key"},
		"additionalProperties": false,
	}
}

func compactOptionSchemaProperties() map[string]any {
	return map[string]any{
		"fields": map[string]any{
			"type":        "array",
			"description": "Top-level object fields to include. Defaults to id, name, snippet, layout, archived, space_id, object. Examples: id, name, snippet, layout, archived, space_id, object, type, icon, properties, markdown. Do not put property keys or visible property names here.",
			"items":       map[string]any{"type": "string"},
		},
		"property_keys": map[string]any{
			"type":        "array",
			"description": "Property keys, property IDs, or visible property names to include in the compact properties object. This automatically enables property output. Do not put top-level fields like id or name here.",
			"items":       map[string]any{"type": "string"},
		},
		"include_properties": map[string]any{
			"type":        "boolean",
			"description": "Include simplified properties. Prefer property_keys when you know the exact properties. If property_keys is empty, only max_properties are included. empty_keys then names properties the object holds with no value (null, \"\", []): left out of properties, but shown by the app; objects-modify-property set null removes them, except internal ones such as description.",
			"default":     false,
		},
		"include_type": map[string]any{
			"type":        "boolean",
			"description": "Include compact object type metadata.",
			"default":     false,
		},
		"include_icon": map[string]any{
			"type":        "boolean",
			"description": "Include icon data.",
			"default":     false,
		},
		"max_properties": map[string]any{
			"type":        "integer",
			"description": "Maximum number of properties to include when include_properties is true and property_keys is empty.",
			"default":     20,
		},
		"max_string_length": map[string]any{
			"type":        "integer",
			"description": "Truncate returned string values longer than this many characters. Use 0 to disable truncation.",
			"default":     500,
		},
	}
}

func compactTypeOptionSchemaProperties() map[string]any {
	return map[string]any{
		"fields": map[string]any{
			"type":        "array",
			"description": "Top-level type fields to include. Defaults to id, key, name, plural_name, layout, archived, object. Do not put linked property keys here.",
			"items":       map[string]any{"type": "string"},
		},
		"property_keys": map[string]any{
			"type":        "array",
			"description": "Linked property keys, property IDs, or visible names to include in the compact type properties object. Use this to inspect formats before create/update property payloads.",
			"items":       map[string]any{"type": "string"},
		},
		"include_properties": map[string]any{
			"type":        "boolean",
			"description": "Include compact linked property definitions. If property_keys is empty, only max_properties are included.",
			"default":     false,
		},
		"include_icon": map[string]any{
			"type":        "boolean",
			"description": "Include icon data.",
			"default":     false,
		},
		"max_properties": map[string]any{
			"type":        "integer",
			"description": "Maximum number of linked properties to include when include_properties is true and property_keys is empty.",
			"default":     20,
		},
		"max_string_length": map[string]any{
			"type":        "integer",
			"description": "Truncate returned string values longer than this many characters. Use 0 to disable truncation.",
			"default":     500,
		},
	}
}

func compactViewOptionSchemaProperties() map[string]any {
	return map[string]any{
		"fields": map[string]any{
			"type":        "array",
			"description": "Top-level view fields to include. Defaults to id, name, layout. Do not put filters or sorts here; use include_filters/include_sorts.",
			"items":       map[string]any{"type": "string"},
		},
		"include_filters": map[string]any{
			"type":        "boolean",
			"description": "Include compact view filter definitions in the response. These are returned metadata, not request filters.",
			"default":     false,
		},
		"include_sorts": map[string]any{
			"type":        "boolean",
			"description": "Include compact view sort definitions in the response. These are returned metadata, not request sorts.",
			"default":     false,
		},
		"max_filters": map[string]any{
			"type":        "integer",
			"description": "Maximum number of filters to include when include_filters is true.",
			"default":     20,
		},
		"max_sorts": map[string]any{
			"type":        "integer",
			"description": "Maximum number of sorts to include when include_sorts is true.",
			"default":     20,
		},
		"max_string_length": map[string]any{
			"type":        "integer",
			"description": "Truncate returned string values longer than this many characters. Use 0 to disable truncation.",
			"default":     500,
		},
	}
}

func compactTypeObject(typeObj map[string]any, maxStringLength int) map[string]any {
	out := map[string]any{}
	for _, field := range []string{"id", "key", "name", "plural_name", "layout", "archived", "object"} {
		copyIfPresent(out, typeObj, field)
	}
	return truncateAny(out, maxStringLength).(map[string]any)
}

func compactProperties(raw any, propertyKeys map[string]bool, maxProperties int, maxStringLength int) map[string]any {
	rawProperties := normalizeRawProperties(raw)
	if len(rawProperties) == 0 {
		return map[string]any{}
	}

	out := map[string]any{}
	for _, rawProperty := range rawProperties {
		property, ok := rawProperty.(map[string]any)
		if !ok {
			continue
		}
		key := propertyOutputKey(property)
		if key == "" {
			continue
		}
		if len(propertyKeys) > 0 && !propertyMatches(property, propertyKeys) {
			continue
		}
		if len(propertyKeys) == 0 {
			if maxProperties == 0 || len(out) >= maxProperties {
				break
			}
		}

		entry := map[string]any{}
		for _, field := range []string{"id", "key", "name", "format"} {
			copyIfPresent(entry, property, field)
		}
		entry["value"] = compactPropertyValue(property, maxStringLength)
		out[key] = truncateAny(entry, maxStringLength)
	}
	return out
}

func compactPropertyDefinitions(raw any, propertyKeys map[string]bool, maxProperties int, maxStringLength int) map[string]any {
	rawProperties := normalizeRawProperties(raw)
	if len(rawProperties) == 0 {
		return map[string]any{}
	}

	out := map[string]any{}
	for _, rawProperty := range rawProperties {
		property, ok := rawProperty.(map[string]any)
		if !ok {
			continue
		}
		key := propertyOutputKey(property)
		if key == "" {
			continue
		}
		if len(propertyKeys) > 0 && !propertyMatches(property, propertyKeys) {
			continue
		}
		if len(propertyKeys) == 0 {
			if maxProperties == 0 || len(out) >= maxProperties {
				break
			}
		}

		entry := map[string]any{}
		for _, field := range []string{"object", "id", "key", "name", "format"} {
			copyIfPresent(entry, property, field)
		}
		out[key] = truncateAny(entry, maxStringLength)
	}
	return out
}

func propertyOutputKey(property map[string]any) string {
	key := stringValue(property["key"])
	if key != "" {
		return key
	}
	return stringValue(property["id"])
}

func normalizeRawProperties(raw any) []any {
	switch v := raw.(type) {
	case []any:
		return v
	case map[string]any:
		out := make([]any, 0, len(v))
		keys := make([]string, 0, len(v))
		for mapKey := range v {
			keys = append(keys, mapKey)
		}
		sort.Strings(keys)
		for _, mapKey := range keys {
			mapValue := v[mapKey]
			property, ok := mapValue.(map[string]any)
			if !ok {
				property = map[string]any{
					"key":   mapKey,
					"value": mapValue,
				}
			} else if stringValue(property["key"]) == "" {
				property["key"] = mapKey
			}
			out = append(out, property)
		}
		return out
	default:
		return nil
	}
}

func propertyMatches(property map[string]any, selectors map[string]bool) bool {
	for _, field := range []string{"key", "id", "name"} {
		value := stringValue(property[field])
		if value == "" {
			continue
		}
		if selectors[value] || selectors[normalizeSelector(value)] {
			return true
		}
	}
	return false
}

func compactPropertyValue(property map[string]any, maxStringLength int) any {
	valueFields := []string{
		"text",
		"number",
		"select",
		"multi_select",
		"selected",
		"selected_objects",
		"date",
		"files",
		"checkbox",
		"url",
		"email",
		"phone",
		"objects",
		"value",
	}
	values := map[string]any{}
	for _, field := range valueFields {
		value, ok := property[field]
		if !ok || value == nil {
			continue
		}
		values[field] = truncateAny(value, maxStringLength)
	}
	if len(values) == 1 {
		for _, value := range values {
			return value
		}
	}
	if len(values) > 0 {
		return values
	}
	return nil
}

func copyIfPresent(dst map[string]any, src map[string]any, key string) {
	if value, ok := src[key]; ok {
		dst[key] = value
	}
}

func addQueryValue(query url.Values, key string, raw any) {
	switch v := raw.(type) {
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, stringValue(item))
		}
		query.Set(key, strings.Join(parts, ","))
	case []string:
		query.Set(key, strings.Join(v, ","))
	default:
		query.Set(key, stringValue(v))
	}
}

func compactJSON(payload any, maxLength int) string {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf("%v", payload)
	}
	text := string(data)
	if maxLength > 0 && len(text) > maxLength {
		return text[:maxLength] + "...(truncated)"
	}
	return text
}

func stringValue(raw any) string {
	switch v := raw.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case fmt.Stringer:
		return strings.TrimSpace(v.String())
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}
}

func truncateAny(value any, maxStringLength int) any {
	switch v := value.(type) {
	case string:
		if maxStringLength > 0 && len(v) > maxStringLength {
			return v[:maxStringLength] + "...(truncated)"
		}
		return v
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, truncateAny(item, maxStringLength))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = truncateAny(item, maxStringLength)
		}
		return out
	default:
		return value
	}
}

func optionalStringSlice(args map[string]any, key string) []string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			value := stringValue(item)
			if value != "" {
				out = append(out, value)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			value := strings.TrimSpace(item)
			if value != "" {
				out = append(out, value)
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
		return out
	default:
		return nil
	}
}

func asStringSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values)*2)
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			out[value] = true
			out[normalizeSelector(value)] = true
		}
	}
	return out
}

func normalizeSelector(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// propertyLinkValueFields are the typed value fields of a property-link entry,
// in the order anytype-heart tries them.
//
// The order is not cosmetic: heart's PropertyLinkWithValue.UnmarshalJSON
// (core/api/model/property.go) is a first-match switch over exactly these keys,
// so an entry carrying two of them is not refused — heart silently takes the
// first one in THIS order and drops the rest, and the write comes back 200 as
// though everything had landed.
var propertyLinkValueFields = []string{
	"text", "number", "select", "multi_select", "date",
	"files", "checkbox", "url", "email", "phone", "objects",
}

// validatePropertyLinks enforces the "key plus exactly one typed value field"
// rule that the tool descriptions promise and nothing else checks.
//
// Both halves of the rule need a guard, for opposite reasons. Zero value fields
// is caught by heart with a 400 ("could not determine property link value
// type"), but only after a round trip and with no mention of which entry was
// wrong. Two value fields is the dangerous half: heart accepts it, writes one
// of them and discards the other without a word, so a caller that sends
// {"key":"x","text":"a","number":1} is told it succeeded and loses the number.
//
// Presence is what counts, not the value: heart tests aux[field] != nil on a
// map[string]json.RawMessage, where an explicit null is still a present key.
// Matching that here keeps the two from disagreeing about what "sent" means.
func validatePropertyLinks(raw any) error {
	if raw == nil {
		return nil
	}
	entries, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("properties must be a list of {key, <one typed value field>} objects")
	}
	for i, element := range entries {
		entry, ok := element.(map[string]any)
		if !ok {
			return fmt.Errorf("properties[%d]: must be an object with a key and one typed value field", i)
		}
		label := strconv.Itoa(i)
		if key := stringValue(entry["key"]); key != "" {
			label = fmt.Sprintf("%d (%q)", i, key)
		}
		present := make([]string, 0, 2)
		for _, field := range propertyLinkValueFields {
			if _, ok := entry[field]; ok {
				present = append(present, field)
			}
		}
		switch {
		case len(present) == 1:
			continue
		case len(present) == 0:
			extra := make([]string, 0, len(entry))
			for field := range entry {
				if field != "key" {
					extra = append(extra, field)
				}
			}
			sort.Strings(extra)
			msg := fmt.Sprintf("properties[%s]: needs exactly one typed value field (%s)",
				label, strings.Join(propertyLinkValueFields, ", "))
			if len(extra) > 0 {
				msg += fmt.Sprintf("; %s is not one of them", strings.Join(extra, ", "))
			}
			return fmt.Errorf("%s. Check the property's format with get-type-compact or list-properties", msg)
		default:
			return fmt.Errorf("properties[%s]: carries %d typed value fields (%s), but only one is allowed. "+
				"Anytype would keep %q and discard the rest without an error — split them into one entry per property",
				label, len(present), strings.Join(present, ", "), present[0])
		}
	}
	return nil
}

// linkTagResolver turns the tag names and keys in the property links of one
// call into option ids before REST sees them. REST takes a tag id or key but
// refuses a name ("invalid select option"), while objects-modify-property and
// the query filters take all three; models reach for the name first.
//
// It connects on first need: a call whose tag values are all ids, or that has
// none, never touches gRPC. When gRPC cannot be reached the links go to REST
// unchanged, which refuses whatever is no tag of the property, so nothing
// invalid can be stored that way.
type linkTagResolver struct {
	s        *mcpServer
	spaceID  string
	client   *anytypefiles.Client
	resolver *anytypefiles.TagResolver
	failed   bool
}

func (s *mcpServer) newLinkTagResolver(spaceID string) *linkTagResolver {
	return &linkTagResolver{s: s, spaceID: spaceID}
}

func (l *linkTagResolver) close() {
	if l.client != nil {
		l.client.Close()
	}
}

func (l *linkTagResolver) connect() bool {
	if l.resolver != nil || l.failed {
		return l.resolver != nil
	}
	client, err := l.s.grpcClient()
	if err == nil {
		l.client = client
		l.resolver, err = client.NewTagResolver(context.Background(), l.spaceID)
	}
	l.failed = err != nil
	return !l.failed
}

// needsResolving is true for a value that may be a name or a key; ids and
// empty values pass untouched.
func needsResolving(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.HasPrefix(v, "bafy")
}

// resolve answers the property links with select and multi_select values
// resolved, leaving the caller's maps alone. Every other field, and the shape
// of each value, stays as sent.
func (l *linkTagResolver) resolve(raw any) (any, error) {
	entries, ok := raw.([]any)
	if !ok {
		return raw, nil
	}
	var out []any
	for i, element := range entries {
		entry, ok := element.(map[string]any)
		if !ok {
			continue
		}
		key := stringValue(entry["key"])
		var values []string
		single, isSingle := entry["select"].(string)
		list, isList := entry["multi_select"].([]any)
		switch {
		case isSingle && needsResolving(single):
			values = []string{single}
		case isList:
			pending := false
			for _, item := range list {
				s, ok := item.(string)
				if !ok {
					pending = false
					break
				}
				values = append(values, s)
				pending = pending || needsResolving(s)
			}
			if !pending {
				values = nil
			}
		}
		if len(values) == 0 || key == "" || !l.connect() {
			continue
		}
		resolved, err := l.resolver.Resolve(key, values)
		if err != nil {
			return nil, fmt.Errorf("properties[%d]: %w", i, err)
		}
		changed := make(map[string]any, len(entry))
		for k, v := range entry {
			changed[k] = v
		}
		if isSingle {
			changed["select"] = resolved[0]
		} else {
			ids := make([]any, len(resolved))
			for j, id := range resolved {
				ids[j] = id
			}
			changed["multi_select"] = ids
		}
		if out == nil {
			out = append([]any(nil), entries...)
		}
		out[i] = changed
	}
	if out == nil {
		return raw, nil
	}
	return out, nil
}

// resolveBodyTags resolves the tag values of a request body's properties.
func (l *linkTagResolver) resolveBodyTags(body map[string]any) error {
	props, ok := body["properties"]
	if !ok {
		return nil
	}
	resolved, err := l.resolve(props)
	if err != nil {
		return err
	}
	body["properties"] = resolved
	return nil
}
