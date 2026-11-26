package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mlett-dev/anytype-extension-mcp/anytypefiles"
)

const (
	serverName    = "anytype-extension-mcp"
	serverVersion = "0.51.1"
	protoVersion  = "2025-11-25"
)

const iconPayloadDescription = "The object's icon. Two shapes are accepted: an emoji, {\"format\":\"emoji\",\"emoji\":\"🍰\"}; an uploaded image, {\"format\":\"file\",\"file\":\"<image object id from file-upload>\"}, which is how a custom picture becomes an icon. A built-in symbol ({\"format\":\"icon\",...}) is refused on objects; only types take one. null, or a shape with an empty value, removes the icon. The icon is a small square next to the title — for the wide banner above it use object-set-cover instead."

const propertyLinkValueDescription = "Property updates must use the typed Anytype property-link shape. Every item needs key plus exactly one typed value field: text, number, select, multi_select, date, files, checkbox, url, email, phone, or objects. Do not send {key, value:null}; Anytype cannot infer the value type from null. select and multi_select take tag ids, keys or names. Use objects for relation/object links, files for file attachments, [] to clear object/file/multi-select links, and an empty string/false only for formats that accept that type."

const searchFilesDescription = "Without types, file objects (types file, image, video, audio; PDFs are file) are searched too and listed after the other results. "

var includeFilesProp = map[string]any{
	"type":        "boolean",
	"description": "Without types: also search file objects. Default true; false gives Anytype's plain search without them.",
	"default":     true,
}

const compactOutputOptionsDescription = "Compact output options are response-shaping only. An omitted icon/property/type in compact output does not mean it is absent in storage. fields selects top-level object fields such as id, name, snippet, layout, archived, space_id, object, type, icon, properties, or markdown. property_keys selects entries inside the returned properties object. Do not put property names in fields, and do not put top-level fields in property_keys."

const bulkCompactOptionsDescription = "For many tools, compact output options such as fields, property_keys, include_properties, include_type, include_icon, and max_properties belong at the top level of the tool call and apply to every returned object. Do not put these compact options inside items."

const queryFiltersDescription = "Additional URL query parameters passed directly to the Anytype REST endpoint. This is not the same as Anytype list-view filter definitions. Use only known API query keys, for example {\"done\":\"false\"} or {\"created_date[gte]\":\"2024-01-01\"}."

type rpcRequest struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method"`
	Params  json.RawMessage  `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Result  any              `json:"result,omitempty"`
	Error   *rpcError        `json:"error,omitempty"`
}

type serverConfig struct {
	grpcAddr        string
	token           string
	timeout         time.Duration
	transferTimeout time.Duration // fetching a download_url and the Anytype upload after it
	apiBaseURL      string
	apiKey          string
	apiVersion      string
	inRoot          string
	outRoot         string
	serverInRoot    string
	serverOutRoot   string
	leanToolset     bool
	unsplashKey     string
	renderURL       string // API of the anytype-render daemon; empty: object-render reports it is not set up
	accountID       string // identity of the account the token belongs to; empty: unknown
	responseBudget  int    // bytes a list tool may answer with; 0: no limit
}

type messageFraming int

const (
	messageFramingContentLength messageFraming = iota
	messageFramingLine
)

type mcpServer struct {
	qualityNative func(string, string) (map[string]any, error)
	cfg           serverConfig

	// lastRawParams is the tools/call params exactly as they arrived, kept for
	// debug-receive-file: the map[string]any the dispatchers get has already
	// lost _meta and the original JSON types, and for a tool whose whole
	// purpose is to report what the connector runtime sent, that lost detail is
	// the answer. The run loop handles one message at a time, so there is
	// nothing here to race with.
	lastRawParams json.RawMessage

	// renders remembers recent object-render results, so ChatGPT's repeated
	// call does not start the browser a second time. Same single-message loop,
	// so no lock.
	renders []renderMemo

	// notes collects what only the server knows about a call (a reused
	// export, the renderer's time, entries cut to the size budget). It is
	// reset for every message and handed out in result._meta.calllog, for a
	// call log kept outside the server (a stdio proxy reads it there).
	notes map[string]any
}

func main() {
	cfg := serverConfig{
		grpcAddr:        getEnv("ANYTYPE_GRPC_ADDR", anytypefiles.DefaultGRPCAddress),
		token:           strings.TrimSpace(os.Getenv("ANYTYPE_SESSION_TOKEN")),
		timeout:         parseDurationEnv("ANYTYPE_TIMEOUT", anytypefiles.DefaultTimeout),
		transferTimeout: parseDurationEnv("ANYTYPE_TRANSFER_TIMEOUT", defaultTransferTimeout),
		apiBaseURL:      getEnv("ANYTYPE_API_BASE_URL", "http://127.0.0.1:31012"),
		apiKey:          strings.TrimSpace(os.Getenv("ANYTYPE_API_KEY")),
		apiVersion:      getEnv("ANYTYPE_API_VERSION", "2025-11-08"),
		inRoot:          getEnv("ANYTYPE_FILES_IN_ROOT", "/data/in"),
		outRoot:         getEnv("ANYTYPE_FILES_OUT_ROOT", "/data/out"),
		serverInRoot:    getEnv("ANYTYPE_FILES_SERVER_IN_ROOT", "/data/in"),
		serverOutRoot:   getEnv("ANYTYPE_FILES_SERVER_OUT_ROOT", "/data/out"),
		leanToolset:     strings.EqualFold(getEnv("ANYTYPE_MCP_TOOLSET", "full"), "lean"),
		unsplashKey:     strings.TrimSpace(os.Getenv("UNSPLASH_ACCESS_KEY")),
		renderURL:       strings.TrimSpace(os.Getenv("ANYTYPE_RENDER_URL")),
		accountID:       accountIDFromEnv(),
		responseBudget:  responseBudgetFromEnv(),
	}

	srv := &mcpServer{cfg: cfg}
	if err := srv.run(os.Stdin, os.Stdout); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(os.Stderr, "%s: %v\n", serverName, err)
		os.Exit(1)
	}
}

func (s *mcpServer) run(stdin io.Reader, stdout io.Writer) error {
	reader := bufio.NewReader(stdin)
	writer := bufio.NewWriter(stdout)

	for {
		body, framing, err := readMessage(reader)
		if err != nil {
			return err
		}

		s.notes = nil
		var req rpcRequest
		if err := json.Unmarshal(body, &req); err != nil {
			resp := rpcResponse{
				JSONRPC: "2.0",
				Error: &rpcError{
					Code:    -32700,
					Message: "parse error: invalid JSON",
				},
			}
			if _, err := writeResponse(writer, framing, resp); err != nil {
				return err
			}
			continue
		}

		resp, send := s.handleRequest(req)
		if send {
			attachNotes(&resp, s.notes)
			if _, err = writeResponse(writer, framing, resp); err != nil {
				return err
			}
		}
	}
}

// note adds a field to the call log line of the message being handled.
// Notes travel in result._meta.calllog; see attachNotes.
func (s *mcpServer) note(key string, value any) {
	if s.notes == nil {
		s.notes = map[string]any{}
	}
	s.notes[key] = value
}

// attachNotes puts the notes of this message into result._meta.calllog, next
// to any _meta the result already has. Clients ignore unknown _meta keys.
func attachNotes(resp *rpcResponse, notes map[string]any) {
	if len(notes) == 0 {
		return
	}
	result, ok := resp.Result.(map[string]any)
	if !ok {
		return
	}
	meta := map[string]any{}
	if existing, present := result["_meta"]; present {
		m, ok := existing.(map[string]any)
		if !ok {
			return
		}
		for k, v := range m {
			meta[k] = v
		}
	}
	meta["calllog"] = notes
	result["_meta"] = meta
}

func (s *mcpServer) handleRequest(req rpcRequest) (rpcResponse, bool) {
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return s.errorResponse(req.ID, -32600, "invalid request: unsupported jsonrpc version"), req.ID != nil
	}

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.ProtocolVersion == "" {
			return s.errorResponse(req.ID, -32602, "initialize requires protocolVersion"), req.ID != nil
		}
		// Both supported revisions use the same tools/resources wire format.
		// Offer our preferred version when a client requests an unsupported one;
		// the client decides whether it can continue (MCP version negotiation).
		version := protoVersion
		if params.ProtocolVersion == "2025-06-18" {
			version = params.ProtocolVersion
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": version,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    serverName,
					"version": serverVersion,
				},
			},
		}, req.ID != nil
	case "notifications/initialized":
		return rpcResponse{}, false
	case "ping":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}, req.ID != nil
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": s.allToolDefs()},
		}, req.ID != nil
	case "tools/call":
		if req.ID == nil {
			return rpcResponse{}, false
		}
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.errorResponse(req.ID, -32602, "invalid params: expected tools/call payload"), true
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}

		s.lastRawParams = req.Params
		// A write can change what a remembered render shows, also when the
		// object's own blocks stay the same (rows of an embedded query).
		if hints, ok := toolAnnotations[params.Name]; !ok || hints.kind != readOnly {
			s.renders = nil
		}
		payload, err := s.callTool(params.Name, params.Arguments)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  toolResult(qualityErrorPayload(err), true),
			}, true
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  toolResult(payload, false),
		}, true
	case "resources/list":
		// Export handles are handed out by file-export, not enumerated. Tool
		// resource links need not appear in resources/list.
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resources": []any{}}}, req.ID != nil
	case "resources/templates/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resourceTemplates": []any{}}}, req.ID != nil
	case "resources/read":
		if req.ID == nil {
			return rpcResponse{}, false
		}
		return s.readExportResource(req), true
	default:
		if req.ID == nil {
			return rpcResponse{}, false
		}
		return s.errorResponse(req.ID, -32601, fmt.Sprintf("method not found: %s", req.Method)), true
	}
}

func (s *mcpServer) callTool(name string, args map[string]any) (any, error) {
	switch name {
	case "file-export":
		return s.toolExport(args)
	case "file-export-many":
		return s.toolExportMany(args)
	case "pdf-inspect":
		return s.toolPDFInspect(args)
	case "pdf-render-pages":
		return s.toolPDFRender(args)
	case "object-render":
		return s.toolObjectRender(args)
	case "file-info":
		return s.toolInfo(args)
	case "file-list-input":
		return s.toolListInput(args)
	case "file-list-output":
		return s.toolListOutput(args)
	case "file-upload":
		return s.toolUpload(args)
	case "file-download":
		return s.toolDownload(args)
	case "file-upload-many":
		return s.toolUploadMany(args)
	case "file-download-many":
		return s.toolDownloadMany(args)
	case "get-list-objects-compact":
		return s.toolListObjectsCompact(args)
	case "get-object-compact":
		return s.toolObjectGetCompact(args)
	case "get-objects-compact-many":
		return s.toolObjectsGetCompactMany(args)
	case "create-objects-compact-many":
		return s.toolObjectsCreateCompactMany(args)
	case "update-object-compact":
		return s.toolObjectUpdateCompact(args)
	case "update-objects-compact-many":
		return s.toolObjectsUpdateCompactMany(args)
	case "search-global-compact":
		return s.toolSearchCompact(args, false)
	case "search-space-compact":
		return s.toolSearchCompact(args, true)
	case "list-objects-compact":
		return s.toolSpaceObjectsCompact(args)
	case "list-types-compact":
		return s.toolListTypesCompact(args)
	case "get-type-compact":
		return s.toolGetTypeCompact(args)
	case "get-list-views-compact":
		return s.toolGetListViewsCompact(args)
	}
	for _, dispatch := range s.extraDispatchers() {
		if res, err, handled := dispatch(name, args); handled {
			return res, err
		}
	}
	return nil, fmt.Errorf("unknown tool %q", name)
}

// allToolDefs is every tool this server offers. It backs tools/list and the
// count that server-info reports, so the two cannot disagree.
func (s *mcpServer) allToolDefs() []any {
	inputRootDesc := fmt.Sprintf("List files staged under the configured input root %q. Use this before upload. Reuse returned relative_path values verbatim for file-upload or file-upload-many, especially for spaces, umlauts, and special characters.", s.cfg.inRoot)
	outputRootDesc := fmt.Sprintf("List files under the configured output root %q after downloads. This tool only lists local output files; it does not download from Anytype.", s.cfg.outRoot)
	return annotateTools(withQualityParams(append([]any{
		map[string]any{
			"name":        "file-info",
			"description": fmt.Sprintf("Show the currently configured roots and exact usage hints. input_root=%q, output_root=%q, server_input_root=%q, server_output_root=%q.", s.cfg.inRoot, s.cfg.outRoot, s.cfg.serverInRoot, s.cfg.serverOutRoot),
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "file-list-input",
			"description": inputRootDesc,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"recursive": map[string]any{
						"type":        "boolean",
						"description": "Whether to recurse into subdirectories.",
					},
					"include_dirs": map[string]any{
						"type":        "boolean",
						"description": "Whether to include directories in the result.",
						"default":     false,
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of entries to return.",
						"default":     500,
					},
				},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "file-list-output",
			"description": outputRootDesc,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"recursive": map[string]any{
						"type":        "boolean",
						"description": "Whether to recurse into subdirectories.",
					},
					"include_dirs": map[string]any{
						"type":        "boolean",
						"description": "Whether to include directories in the result.",
						"default":     false,
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of entries to return.",
						"default":     500,
					},
				},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "file-upload",
			"description": fmt.Sprintf("Upload a staged local file from the configured input root to Anytype. input_root=%q, server_input_root=%q. staged_path may be absolute under input_root or a relative_path previously returned by file-list-input. IMPORTANT: use the exact filename/path as listed on disk. Spaces are allowed and must not be rewritten to underscores. The returned object_id is a normal Anytype file or image object: pass it to object-set-cover for a cover, or to update-object-compact as {\"format\":\"file\",\"file\":\"<object_id>\"} for an icon. This tool can only reach files that are already in the input root of THIS server; for a file your own runtime holds, use file-upload-attachment instead.", s.cfg.inRoot, s.cfg.serverInRoot),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_id": map[string]any{
						"type":        "string",
						"description": "Target Anytype space ID.",
					},
					"staged_path": map[string]any{
						"type":        "string",
						"description": fmt.Sprintf("Absolute path under %q or a relative path beneath it. Prefer relative_path values returned by file-list-input and reuse them verbatim. Spaces are allowed and must not be rewritten.", s.cfg.inRoot),
					},
					"type": map[string]any{
						"type":        "string",
						"description": "File type hint.",
						"enum":        []string{"file", "image", "video", "audio", "none"},
					},
					"style": map[string]any{
						"type":        "string",
						"description": "Display style hint.",
						"enum":        []string{"auto", "link", "embed"},
					},
				},
				"required":             []string{"space_id", "staged_path"},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "file-download",
			"description": fmt.Sprintf("Download a file object from Anytype into the configured output root. output_root=%q, server_output_root=%q. If target_name is set, it must be a plain filename only (no path separators).", s.cfg.outRoot, s.cfg.serverOutRoot),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"object_id": map[string]any{
						"type":        "string",
						"description": "Anytype file object ID.",
					},
					"target_name": map[string]any{
						"type":        "string",
						"description": fmt.Sprintf("Optional output filename under %q.", s.cfg.outRoot),
					},
				},
				"required":             []string{"object_id"},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "file-upload-many",
			"description": fmt.Sprintf("Upload multiple staged files in one call. input_root=%q, server_input_root=%q. Use relative_path values returned by file-list-input verbatim. Spaces are allowed and must not be rewritten to underscores. default_type/default_style are top-level defaults; per-item type/style override only that item.", s.cfg.inRoot, s.cfg.serverInRoot),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_id": map[string]any{
						"type":        "string",
						"description": "Target Anytype space ID.",
					},
					"default_type": map[string]any{
						"type":        "string",
						"description": "Default file type hint.",
						"enum":        []string{"file", "image", "video", "audio", "none"},
					},
					"default_style": map[string]any{
						"type":        "string",
						"description": "Default display style hint.",
						"enum":        []string{"auto", "link", "embed"},
					},
					"stop_on_error": map[string]any{
						"type":        "boolean",
						"description": "Stop at first error instead of continuing.",
					},
					"items": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"staged_path": map[string]any{
									"type":        "string",
									"description": fmt.Sprintf("Absolute path under %q or a relative_path from file-list-input. Reuse the path verbatim; do not rename or normalize spaces, umlauts, or special characters.", s.cfg.inRoot),
								},
								"type": map[string]any{
									"type": "string",
									"enum": []string{"file", "image", "video", "audio", "none"},
								},
								"style": map[string]any{
									"type": "string",
									"enum": []string{"auto", "link", "embed"},
								},
							},
							"required":             []string{"staged_path"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"space_id", "items"},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "file-download-many",
			"description": fmt.Sprintf("Download multiple Anytype file objects into the configured output root %q. Each item needs an Anytype file object_id. target_name, when provided, must be a plain filename only, not a path.", s.cfg.outRoot),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stop_on_error": map[string]any{
						"type":        "boolean",
						"description": "Stop at first error instead of continuing.",
					},
					"items": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"object_id": map[string]any{
									"type":        "string",
									"description": "Anytype file object ID.",
								},
								"target_name": map[string]any{
									"type":        "string",
									"description": fmt.Sprintf("Optional output filename under %q.", s.cfg.outRoot),
								},
							},
							"required":             []string{"object_id"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"items"},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "get-list-objects-compact",
			"description": "REST wrapper for Anytype get-list-objects with compact output for a collection/set view. Calls the local Anytype API and returns stable top-level fields plus optional selected properties. Requires list_id and view_id; use get-list-views-compact first if the view_id is unknown. " + compactOutputOptionsDescription,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space_id": map[string]any{
						"type":        "string",
						"description": "Anytype space ID.",
					},
					"list_id": map[string]any{
						"type":        "string",
						"description": "Collection or set object ID.",
					},
					"view_id": map[string]any{
						"type":        "string",
						"description": "View ID used by Anytype's get-list-objects endpoint.",
					},
					"offset": map[string]any{
						"type":        "integer",
						"description": "Number of items to skip.",
						"default":     0,
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of items to request.",
						"default":     50,
					},
					"fields": map[string]any{
						"type":        "array",
						"description": "Top-level fields to include. Defaults to id, name, snippet, layout, archived, space_id, object.",
						"items":       map[string]any{"type": "string"},
					},
					"property_keys": map[string]any{
						"type":        "array",
						"description": "Property keys, IDs, or visible names to include in the compact properties object.",
						"items":       map[string]any{"type": "string"},
					},
					"include_properties": map[string]any{
						"type":        "boolean",
						"description": "Include simplified properties. If property_keys is empty, only max_properties are included.",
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
					"filters": map[string]any{
						"type":                 "object",
						"description":          queryFiltersDescription,
						"additionalProperties": true,
					},
				},
				"required":             []string{"space_id", "list_id", "view_id"},
				"additionalProperties": false,
			},
		},
		map[string]any{
			"name":        "get-object-compact",
			"description": "REST wrapper for Anytype get-object with compact output. Returns stable object fields by default and optional markdown/type/icon/properties. Use format:\"md\" only when markdown body is needed. " + compactOutputOptionsDescription,
			"inputSchema": compactObjectToolSchema([]string{"space_id", "object_id"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID.",
				},
				"object_id": map[string]any{
					"type":        "string",
					"description": "Anytype object ID.",
				},
				"format": map[string]any{
					"type":        "string",
					"description": "Optional object body format.",
					"enum":        []string{"md"},
				},
			}),
		},
		map[string]any{
			"name":        "get-objects-compact-many",
			"description": "REST wrapper for fetching multiple Anytype objects in one MCP call. Uses the same compact options as get-object-compact and returns per-object results with index, object_id, object or error. " + bulkCompactOptionsDescription,
			"inputSchema": compactObjectToolSchema([]string{"space_id", "object_ids"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID shared by all objects.",
				},
				"object_ids": map[string]any{
					"type":        "array",
					"description": "Anytype object IDs to fetch. Use this instead of many repeated get-object-compact calls when the same compact options apply.",
					"items":       map[string]any{"type": "string"},
				},
				"format": map[string]any{
					"type":        "string",
					"description": "Optional object body format applied to every fetched object.",
					"enum":        []string{"md"},
				},
				"stop_on_error": map[string]any{
					"type":        "boolean",
					"description": "Stop at first failed object instead of continuing.",
					"default":     false,
				},
			}),
		},
		map[string]any{
			"name":        "create-objects-compact-many",
			"description": "Create multiple Anytype objects in one MCP call and return compact per-object results. Each item is sent as one create-object request. Each item must include type_key. Use body for initial content; update tools use markdown instead. Icon writes are verified: Anytype can store an icon and still report the previous one, so these tools re-check what the API reports and repair it where possible. When the requested icon is not in effect, the result carries icon_applied:false with an icon_warning explaining why, and reports the write as not applied. An item whose icon is not in effect is counted in error_count even though the object was created, and stop_on_error stops on it like on any other failure. " + bulkCompactOptionsDescription,
			"inputSchema": compactObjectToolSchema([]string{"space_id", "items"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID where all objects are created.",
				},
				"stop_on_error": map[string]any{
					"type":        "boolean",
					"description": "Stop at first failed object instead of continuing.",
					"default":     false,
				},
				"items": map[string]any{
					"type":        "array",
					"description": "Objects to create. Each item must include type_key and may include name, body, icon, properties, and template_id. Do not put response compact options inside items.",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"type_key": map[string]any{
								"type":        "string",
								"description": "Object type key, for example page, task, or another type key from list-types-compact/get-type-compact.",
							},
							"name": map[string]any{
								"type":        "string",
								"description": "Name of the new object.",
							},
							"body": map[string]any{
								"type":        "string",
								"description": "Initial object body. Markdown syntax is supported by Anytype.",
							},
							"icon": map[string]any{
								"type":                 "object",
								"description":          iconPayloadDescription,
								"additionalProperties": true,
							},
							"properties": map[string]any{
								"type":        "array",
								"description": propertyLinkValueDescription + " Examples: {\"key\":\"description\",\"text\":\"Some text\"}, {\"key\":\"attachments\",\"files\":[\"FILE_OBJECT_ID\"]}, {\"key\":\"related\",\"objects\":[\"OBJECT_ID\"]}.",
								"items":       propertyLinkValueSchema(),
							},
							"template_id": map[string]any{
								"type":        "string",
								"description": "Optional template ID to use for creation.",
							},
						},
						"required":             []string{"type_key"},
						"additionalProperties": false,
					},
				},
			}),
		},
		map[string]any{
			"name":        "update-object-compact",
			"description": "REST wrapper for Anytype update-object with compact acknowledgement. Sends update fields to Anytype and returns a compact updated object. For properties, use typed fields such as text, number, select, multi_select, date, files, checkbox, url, email, phone, or objects; never send value:null because Anytype cannot determine the property link value type. Icon writes are verified: Anytype can store an icon and still report the previous one, so these tools re-check what the API reports and repair it where possible. When the requested icon is not in effect, the result carries icon_applied:false with an icon_warning explaining why, and reports the write as not applied. updated is true only when every requested field, the icon included, is in effect.",
			"inputSchema": compactObjectToolSchema([]string{"space_id", "object_id"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID.",
				},
				"object_id": map[string]any{
					"type":        "string",
					"description": "Anytype object ID.",
				},
				"icon": map[string]any{
					"type":                 []string{"object", "null"},
					"description":          iconPayloadDescription,
					"additionalProperties": true,
				},
				"markdown": map[string]any{
					"type":        "string",
					"description": "Updated markdown body.",
				},
				"name": map[string]any{
					"type":        "string",
					"description": "Updated object name.",
				},
				"properties": map[string]any{
					"type":        "array",
					"description": propertyLinkValueDescription + " Examples: {\"key\":\"description\",\"text\":\"Some text\"}, {\"key\":\"attachments\",\"files\":[\"FILE_OBJECT_ID\"]}, {\"key\":\"related\",\"objects\":[\"OBJECT_ID\"]}.",
					"items":       propertyLinkValueSchema(),
				},
				"type_key": map[string]any{
					"type":        "string",
					"description": "Updated object type key.",
				},
			}),
		},
		map[string]any{
			"name":        "update-objects-compact-many",
			"description": "Update multiple Anytype objects in one MCP call and return compact per-object results. Each item is sent as one update-object request. For properties, use typed fields such as text, number, select, multi_select, date, files, checkbox, url, email, phone, or objects; never send value:null because Anytype cannot determine the property link value type. Icon writes are verified: Anytype can store an icon and still report the previous one, so these tools re-check what the API reports and repair it where possible. When the requested icon is not in effect, the result carries icon_applied:false with an icon_warning explaining why, and reports the write as not applied. An item whose icon is not in effect is counted in error_count, and stop_on_error stops on it like on any other failure. " + bulkCompactOptionsDescription,
			"inputSchema": compactObjectToolSchema([]string{"space_id", "items"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID shared by all objects.",
				},
				"stop_on_error": map[string]any{
					"type":        "boolean",
					"description": "Stop at first failed object instead of continuing.",
					"default":     false,
				},
				"items": map[string]any{
					"type":        "array",
					"description": "Object updates. Each item must include object_id and at least one update field: icon, markdown, name, properties, or type_key. Do not put response compact options inside items.",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"object_id": map[string]any{
								"type":        "string",
								"description": "Anytype object ID to update.",
							},
							"icon": map[string]any{
								"type":                 []string{"object", "null"},
								"description":          iconPayloadDescription,
								"additionalProperties": true,
							},
							"markdown": map[string]any{
								"type":        "string",
								"description": "Updated markdown body.",
							},
							"name": map[string]any{
								"type":        "string",
								"description": "Updated object name.",
							},
							"properties": map[string]any{
								"type":        "array",
								"description": propertyLinkValueDescription + " Examples: {\"key\":\"description\",\"text\":\"Some text\"}, {\"key\":\"attachments\",\"files\":[\"FILE_OBJECT_ID\"]}, {\"key\":\"related\",\"objects\":[\"OBJECT_ID\"]}.",
								"items":       propertyLinkValueSchema(),
							},
							"type_key": map[string]any{
								"type":        "string",
								"description": "Updated object type key.",
							},
						},
						"required":             []string{"object_id"},
						"additionalProperties": false,
					},
				},
			}),
		},
		map[string]any{
			"name":        "search-global-compact",
			"description": "REST wrapper for Anytype global search with compact object results across accessible spaces. Use query for text search and types for object type keys. " + searchFilesDescription + compactOutputOptionsDescription,
			"inputSchema": compactObjectToolSchema([]string{}, map[string]any{
				"offset": map[string]any{
					"type":        "integer",
					"description": "Number of items to skip.",
					"default":     0,
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of items to request.",
					"default":     50,
				},
				"query": map[string]any{
					"type":        "string",
					"description": "Search query.",
				},
				"sort": map[string]any{
					"type":                 "object",
					"description":          "Sort payload accepted by Anytype search.",
					"additionalProperties": true,
				},
				"types": map[string]any{
					"type":        "array",
					"description": "Object type keys to include.",
					"items":       map[string]any{"type": "string"},
				},
				"include_files": includeFilesProp,
			}),
		},
		map[string]any{
			"name":        "search-space-compact",
			"description": "REST wrapper for Anytype search within one space with compact object results. Use query for text search and types for object type keys. Prefer this over global search when space_id is known. " + searchFilesDescription + compactOutputOptionsDescription,
			"inputSchema": compactObjectToolSchema([]string{"space_id"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID.",
				},
				"offset": map[string]any{
					"type":        "integer",
					"description": "Number of items to skip.",
					"default":     0,
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of items to request.",
					"default":     50,
				},
				"query": map[string]any{
					"type":        "string",
					"description": "Search query.",
				},
				"sort": map[string]any{
					"type":                 "object",
					"description":          "Sort payload accepted by Anytype search.",
					"additionalProperties": true,
				},
				"types": map[string]any{
					"type":        "array",
					"description": "Object type keys to include.",
					"items":       map[string]any{"type": "string"},
				},
				"include_files": includeFilesProp,
			}),
		},
		map[string]any{
			"name":        "list-objects-compact",
			"description": "REST wrapper for Anytype list-objects with compact object results from one space. Use this for broad object listing, not for collection/set view rows; use get-list-objects-compact when list_id and view_id matter. " + compactOutputOptionsDescription,
			"inputSchema": compactObjectToolSchema([]string{"space_id"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID.",
				},
				"offset": map[string]any{
					"type":        "integer",
					"description": "Number of items to skip.",
					"default":     0,
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of items to request.",
					"default":     50,
				},
				"filters": map[string]any{
					"type":                 "object",
					"description":          queryFiltersDescription,
					"additionalProperties": true,
				},
			}),
		},
		map[string]any{
			"name":        "list-types-compact",
			"description": "List the object types of a space. Use this to discover type keys for create-objects-compact-many and type IDs for the type tools. Property definitions and icons are omitted here because they multiply by the number of types: pass include_properties=true to include them, or read a single type with get-type-compact, which returns them by default. Do not confuse type fields with object fields.",
			"inputSchema": compactTypeToolSchema([]string{"space_id"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID.",
				},
				"offset": map[string]any{
					"type":        "integer",
					"description": "Number of items to skip.",
					"default":     0,
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of items to request.",
					"default":     50,
				},
				"filters": map[string]any{
					"type":                 "object",
					"description":          queryFiltersDescription,
					"additionalProperties": true,
				},
			}),
		},
		map[string]any{
			"name":        "get-type-compact",
			"description": "Read one object type, including the properties linked to it — a type's properties are returned by default here, because they are what defines the type. Use this before property updates to inspect property keys and formats. type_id is the bafyrei... id from list-types-compact; the type key is NOT accepted and returns 500. Pass include_properties=false to omit the properties.",
			// include_properties defaults to true here and to false in
			// list-types-compact, and the two share the option helper — so the
			// entry has to be overridden after it, or the schema advertises
			// list-types-compact's default for a tool that does not use it.
			"inputSchema": withOverrides(compactTypeToolSchema([]string{"space_id", "type_id"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID.",
				},
				"type_id": map[string]any{
					"type":        "string",
					"description": "Type ID: the bafyrei... id from list-types-compact. The type key is NOT accepted here and returns 500.",
				},
			}), map[string]any{
				"include_properties": map[string]any{
					"type":        "boolean",
					"description": "Include compact linked property definitions. Defaults to true for this tool, because a type's properties are what defines it. If property_keys is empty, only max_properties are included.",
					"default":     true,
				},
			}),
		},
		map[string]any{
			"name": "get-list-views-compact",
			"description": "REST wrapper for Anytype get-list-views with compact view metadata for a collection/set. Use this to find the view_id required by get-list-objects-compact. Omits filters and sorts unless include_filters/include_sorts are true.\n\n" +
				"The filters it returns are LOSSY, and not because of this wrapper: the REST endpoint types a filter value as a string, so anything that is not one comes back as \"\". A checkbox filter reads as value \"\" instead of false, and an object filter as \"\" instead of its list of ids. Conditions and layouts also arrive in the REST spelling (eq, ne, nempty, grid) rather than the one the query-* tools take. Use query-inspect when the actual filter values matter \u2014 it reads the same views over gRPC and reports them typed and in the write vocabulary.",
			"inputSchema": compactViewToolSchema([]string{"space_id", "list_id"}, map[string]any{
				"space_id": map[string]any{
					"type":        "string",
					"description": "Anytype space ID.",
				},
				"list_id": map[string]any{
					"type":        "string",
					"description": "Collection or set object ID.",
				},
				"offset": map[string]any{
					"type":        "integer",
					"description": "Number of items to skip.",
					"default":     0,
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of items to request.",
					"default":     50,
				},
			}),
		},
	}, s.extraToolDefs()...)))
}

// extraToolDefs collects the tool groups that live outside the literal above.
// Their order is the order a client sees them in tools/list.
func (s *mcpServer) extraToolDefs() []any {
	var defs []any
	for _, group := range [][]any{
		s.restToolDefs(), s.queryToolDefs(), s.blockToolDefs(),
		s.tableToolDefs(), s.objectToolDefs(), s.transferToolDefs(),
		s.extrasToolDefs(), s.spaceOpsToolDefs(), s.sidebarToolDefs(),
		s.coverToolDefs(),
		s.usageToolDefs(), s.serverInfoToolDefs(), s.qualityToolDefs(), s.propertyTypeToolDefs(),
		s.debugToolDefs(), s.openAIFileToolDefs(), s.attachmentToolDefs(),
		s.exportToolDefs(), s.pdfToolDefs(), s.renderToolDefs(),
	} {
		defs = append(defs, group...)
	}
	return defs
}

// toolDispatcher handles a tool if it owns the name, reporting that via the
// bool so the next group gets a turn otherwise.
type toolDispatcher func(name string, args map[string]any) (map[string]any, error, bool)

func (s *mcpServer) extraDispatchers() []toolDispatcher {
	return []toolDispatcher{
		s.dispatchRestTool, s.dispatchQueryTool, s.dispatchBlockTool,
		s.dispatchTableTool, s.dispatchObjectTool, s.dispatchTransferTool,
		s.dispatchExtrasTool, s.dispatchSpaceOpsTool, s.dispatchSidebarTool,
		s.dispatchCoverTool,
		s.dispatchUsageTool, s.dispatchServerInfoTool, s.dispatchQualityTool, s.dispatchPropertyTypeTool,
		s.dispatchDebugTool, s.dispatchAttachmentTool,
	}
}

// nativeToolResult keeps MCP content blocks out of the JSON-to-text wrapper.
// Only the small metadata gets a text fallback and structuredContent entry.
type nativeToolResult struct {
	Metadata map[string]any
	Content  []map[string]any
}

func toolResult(payload any, isError bool) map[string]any {
	var nativeContent []map[string]any
	if native, ok := payload.(nativeToolResult); ok {
		payload = native.Metadata
		nativeContent = native.Content
	}
	encoded, err := json.Marshal(payload)
	text := ""
	if err != nil {
		text = fmt.Sprintf(`{"error":"failed to encode result: %v"}`, err)
	} else {
		text = string(encoded)
	}

	return map[string]any{
		"content": append([]map[string]any{
			{
				"type": "text",
				"text": text,
			},
		}, nativeContent...),
		"structuredContent": payload,
		"isError":           isError,
	}
}

func requiredString(args map[string]any, key string) (string, error) {
	value := optionalString(args, key)
	if value == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return value, nil
}

func requiredRawString(args map[string]any, key string) (string, error) {
	value := rawOptionalString(args, key)
	if value == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return value, nil
}

func optionalString(args map[string]any, key string) string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}
}

func rawOptionalString(args map[string]any, key string) string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return v
	default:
		return fmt.Sprintf("%v", v)
	}
}

func optionalBool(args map[string]any, key string, fallback bool) bool {
	raw, ok := args[key]
	if !ok || raw == nil {
		return fallback
	}
	v, ok := raw.(bool)
	if !ok {
		return fallback
	}
	return v
}

func optionalInt(args map[string]any, key string, fallback int) int {
	raw, ok := args[key]
	if !ok || raw == nil {
		return fallback
	}
	switch v := raw.(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return fallback
	}
}

func asObjectSlice(raw any) ([]map[string]any, error) {
	rawSlice, ok := raw.([]any)
	if !ok {
		return nil, errors.New("must be an array")
	}
	out := make([]map[string]any, 0, len(rawSlice))
	for i, item := range rawSlice {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("item %d must be an object", i)
		}
		out = append(out, obj)
	}
	return out, nil
}

func ensureDir(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("empty directory path")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absPath, 0755); err != nil {
		return "", err
	}
	return absPath, nil
}

func resolveUnderRoot(root string, value string, allowDir bool) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}

	if strings.TrimSpace(value) == "" {
		return "", errors.New("empty path")
	}

	candidate := value
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(rootAbs, candidate)
	}
	candidateAbs, err := filepath.Abs(candidate)
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(rootAbs, candidateAbs)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside root %q", candidateAbs, rootAbs)
	}

	info, err := os.Stat(candidateAbs)
	if err != nil {
		return "", err
	}
	if !allowDir && info.IsDir() {
		return "", fmt.Errorf("path %q is a directory", candidateAbs)
	}

	return candidateAbs, nil
}

func validateTargetName(name string) error {
	if name == "" {
		return errors.New("empty filename")
	}
	if name != filepath.Base(name) {
		return errors.New("must be a plain filename, not a path")
	}
	if strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return errors.New("must not contain path separators")
	}
	if name == "." || name == ".." {
		return errors.New("invalid filename")
	}
	return nil
}

func readMessage(r *bufio.Reader) ([]byte, messageFraming, error) {
	line, err := readNonEmptyLine(r)
	if err != nil {
		return nil, messageFramingContentLength, err
	}

	trimmedLine := strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(strings.TrimLeft(trimmedLine, " \t"), "{") {
		return []byte(trimmedLine), messageFramingLine, nil
	}

	contentLength := -1

	for {
		if trimmedLine == "" {
			break
		}

		parts := strings.SplitN(trimmedLine, ":", 2)
		if len(parts) != 2 {
			return nil, messageFramingContentLength, fmt.Errorf("invalid header line %q", trimmedLine)
		}
		headerName := strings.ToLower(strings.TrimSpace(parts[0]))
		headerValue := strings.TrimSpace(parts[1])
		if headerName == "content-length" {
			parsed, err := strconv.Atoi(headerValue)
			if err != nil {
				return nil, messageFramingContentLength, fmt.Errorf("invalid Content-Length: %w", err)
			}
			contentLength = parsed
		}

		line, err = r.ReadString('\n')
		if err != nil {
			return nil, messageFramingContentLength, err
		}
		trimmedLine = strings.TrimRight(line, "\r\n")
	}

	if contentLength < 0 {
		return nil, messageFramingContentLength, errors.New("missing Content-Length header")
	}

	body := make([]byte, contentLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, messageFramingContentLength, err
	}
	return body, messageFramingContentLength, nil
}

func readNonEmptyLine(r *bufio.Reader) (string, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(line) != "" {
			return line, nil
		}
	}
}

// writeResponse sends one response and returns the size of its JSON body.
func writeResponse(w *bufio.Writer, framing messageFraming, response rpcResponse) (int, error) {
	data, err := json.Marshal(response)
	if err != nil {
		return 0, err
	}

	if framing == messageFramingLine {
		if _, err := w.Write(data); err != nil {
			return 0, err
		}
		if err := w.WriteByte('\n'); err != nil {
			return 0, err
		}
	} else {
		if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
			return 0, err
		}
		if _, err := w.Write(data); err != nil {
			return 0, err
		}
	}
	return len(data), w.Flush()
}

// heartErrorHints put a plain statement in front of heart's wording for
// failures any tool can run into, so a model need not guess what "tree does
// not exist" means. heart's text stays behind it for diagnosis.
var heartErrorHints = []struct{ marker, hint string }{
	{"tree does not exist", "object not found in this space (wrong object_id, or it is in another space)"},
	{"space not exists", "space not found (wrong space_id, or this account is not a member)"},
}

func explainError(msg string) string {
	for _, h := range heartErrorHints {
		if strings.Contains(msg, h.marker) {
			return h.hint + ": " + msg
		}
	}
	return msg
}

func (s *mcpServer) errorResponse(id *json.RawMessage, code int, message string) rpcResponse {
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &rpcError{
			Code:    code,
			Message: message,
		},
	}
}

func parseDurationEnv(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func getEnv(key string, fallback string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	return value
}

// accountIDFromEnv names the account this server writes as: ANYTYPE_ACCOUNT_ID,
// or the accountId anytype-cli keeps in its config, which the launcher mounts
// read-only (the file holds secrets as well; only this one field is read).
func accountIDFromEnv() string {
	if id := strings.TrimSpace(os.Getenv("ANYTYPE_ACCOUNT_ID")); id != "" {
		return id
	}
	raw, err := os.ReadFile(getEnv("ANYTYPE_CLI_CONFIG", "/root/.anytype/config.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		AccountID string `json:"accountId"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	return strings.TrimSpace(cfg.AccountID)
}
