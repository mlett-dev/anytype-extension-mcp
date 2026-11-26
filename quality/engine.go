// Package quality validates writes against live Anytype schema. It stores no
// objects or schema: a Session is a bounded snapshot for one operation only.
package quality

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"
)

type Object = map[string]any
type API func(method, path string, query url.Values, body any) (Object, error)

// Native supplies metadata the v1 REST representation omits. Errors fail closed.
type Native func(space, id string) (Object, error)
type Engine struct {
	API    API
	Native Native
	Config Config
}
type Config struct {
	Spaces map[string]Workspace `json:"spaces"`
}
type Workspace struct {
	Views []ViewRule        `json:"views,omitempty"`
	Types map[string]Policy `json:"types"`
}
type Policy struct {
	AutoInherit   *bool         `json:"auto_inherit,omitempty"`
	TemplateID    string        `json:"template_id,omitempty"`
	Required      []string      `json:"required,omitempty"`
	Defaults      []Object      `json:"defaults,omitempty"`
	Inherit       []Inheritance `json:"inherit,omitempty"`
	Conditions    []Condition   `json:"conditions,omitempty"`
	DuplicateKeys []string      `json:"duplicate_keys,omitempty"`
}
type Inheritance struct {
	Property string `json:"property"`
	Via      string `json:"via,omitempty"`
	Source   string `json:"source,omitempty"`
}
type Condition struct {
	Property string   `json:"property"`
	Equals   any      `json:"equals"`
	Required []string `json:"required,omitempty"`
	Defaults []Object `json:"defaults,omitempty"`
}
type Issue struct {
	Code       string `json:"code"`
	Property   string `json:"property,omitempty"`
	Question   string `json:"question"`
	Candidates any    `json:"candidates,omitempty"`
}
type Plan struct {
	NativeGenerated map[string]bool `json:"native_generated_properties,omitempty"`
	SpaceID         string          `json:"space_id"`
	ObjectID        string          `json:"object_id,omitempty"`
	Body            Object          `json:"body"`
	Type            Object          `json:"type"`
	TemplateID      string          `json:"template_id,omitempty"`
	Applied         []Object        `json:"applied,omitempty"`
	Issues          []Issue         `json:"clarifications,omitempty"`
	Warnings        []Issue         `json:"warnings,omitempty"`
	Expected        Object          `json:"-"`
	Before          Object          `json:"-"`
	Template        Object          `json:"-"`
}

func (p *Plan) Ready() bool { return len(p.Issues) == 0 }

type Rejected struct{ Plan *Plan }

func (e *Rejected) Error() string {
	b, _ := json.Marshal(Object{"status": "needs_clarification", "written": false, "quality": e.Plan})
	return string(b)
}

type Session struct {
	e         *Engine
	Space     string
	base      string
	Props     map[string]Object
	Aliases   map[string]string
	Types     []Object
	templates map[string][]Object
	objects   map[string]Object
}

func String(v any) string { s, _ := v.(string); return s }
func Maps(v any) []Object {
	var out []Object
	switch a := v.(type) {
	case []any:
		for _, v := range a {
			if m, ok := v.(map[string]any); ok {
				out = append(out, m)
			}
		}
	case []Object:
		out = a
	}
	return out
}
func Clone(m Object) Object {
	b, _ := json.Marshal(m)
	var out Object
	_ = json.Unmarshal(b, &out)
	if out == nil {
		return Object{}
	}
	return out
}
func Empty(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case []string:
		return len(x) == 0
	}
	return false
}
func equal(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
func ids(v any) []string {
	switch x := v.(type) {
	case string:
		if x != "" {
			return []string{x}
		}
	case []string:
		return x
	case []any:
		var out []string
		for _, v := range x {
			if s := String(v); s != "" {
				out = append(out, s)
			} else if m, ok := v.(map[string]any); ok {
				if s := String(m["id"]); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	case map[string]any:
		if s := String(x["id"]); s != "" {
			return []string{s}
		}
	}
	return nil
}
func field(format string) string {
	switch format {
	case "object":
		return "objects"
	case "file":
		return "files"
	}
	return format
}
func canonical(f string, v any) any {
	if f == "select" {
		a := ids(v)
		if len(a) == 1 {
			return a[0]
		}
		if len(a) == 0 {
			return ""
		}
	}
	if f == "objects" || f == "files" || f == "multi_select" {
		a := ids(v)
		if a == nil {
			return []string{}
		}
		return a
	}
	return v
}
func Value(p Object) any {
	f := field(String(p["format"]))
	if v, ok := p[f]; ok {
		return canonical(f, v)
	}
	for _, k := range []string{"text", "number", "select", "multi_select", "date", "files", "checkbox", "url", "email", "phone", "objects"} {
		if v, ok := p[k]; ok {
			return canonical(k, v)
		}
	}
	return nil
}
func inputValue(p Object) any {
	for _, k := range []string{"text", "number", "select", "multi_select", "date", "files", "checkbox", "url", "email", "phone", "objects"} {
		if v, ok := p[k]; ok {
			return v
		}
	}
	return nil
}
func Values(o Object) Object {
	out := Object{}
	for _, p := range Maps(o["properties"]) {
		out[String(p["key"])] = Value(p)
	}
	return out
}
func TypeKey(o Object) string { t, _ := o["type"].(map[string]any); return String(t["key"]) }

// fileTypeKeys are the bundled types anytype-heart gives uploaded files. PDFs
// use "file"; the pdf layout has no type of its own.
var fileTypeKeys = map[string]bool{"file": true, "image": true, "audio": true, "video": true}

// IsFileObject tells file objects apart by their type key, not by "layout":
// REST v1 maps every file layout (file, image, audio, video, pdf) to "basic",
// so a layout check rejects every real file.
func IsFileObject(o Object) bool { return fileTypeKeys[TypeKey(o)] }
func (s *Session) List(path string) ([]Object, error) {
	var all []Object
	for offset := 0; offset < 10000; {
		r, err := s.e.API("GET", s.base+path, url.Values{"offset": {fmt.Sprint(offset)}, "limit": {"100"}}, nil)
		if err != nil {
			return nil, err
		}
		rows := Maps(r["data"])
		all = append(all, rows...)
		offset += len(rows)
		more := len(rows) == 100
		if p, ok := r["pagination"].(map[string]any); ok {
			if b, ok := p["has_more"].(bool); ok {
				more = b
			}
		} else if b, ok := r["has_more"].(bool); ok {
			more = b
		}
		if !more {
			return all, nil
		}
		if len(rows) == 0 {
			return nil, fmt.Errorf("pagination made no progress for %s", path)
		}
	}
	return nil, fmt.Errorf("schema scan exceeds 10000 rows; refusing incomplete validation")
}
func (e *Engine) Open(space string) (*Session, error) {
	s := &Session{e: e, Space: space, base: "/v1/spaces/" + url.PathEscape(space), Props: map[string]Object{}, Aliases: map[string]string{}, templates: map[string][]Object{}, objects: map[string]Object{}}
	props, err := s.List("/properties")
	if err != nil {
		return nil, err
	}
	for _, p := range props {
		k := String(p["key"])
		s.Props[k] = p
		s.Aliases[k] = k
		s.Aliases[String(p["id"])] = k
	}
	s.Types, err = s.List("/types")
	if err != nil {
		return nil, err
	}
	if e.Native != nil {
		n, err := e.Native(space, "")
		if err != nil {
			return nil, err
		}
		for _, p := range Maps(n["properties"]) {
			if def := s.Props[String(p["key"])]; def != nil {
				for _, field := range []string{"read_only", "object_types", "max_count"} {
					if value, ok := p[field]; ok {
						def[field] = value
					}
				}
				if internal := String(p["internal_key"]); internal != "" {
					s.Aliases[internal] = String(p["key"])
				}
			}
		}
	}
	return s, nil
}

// RegisterNative adds a property the native write path resolved but REST does
// not list (a bundled relation absent from the space index). It is validated
// like any other; marked native_only, it is verified natively, not via REST.
func (s *Session) RegisterNative(def Object) {
	k := String(def["key"])
	if k == "" || s.Props[k] != nil {
		return
	}
	def = Clone(def)
	def["native_only"] = true
	s.Props[k] = def
	s.Aliases[k] = k
}
func (s *Session) Object(id string) (Object, error) {
	if o, ok := s.objects[id]; ok {
		return o, nil
	}
	return s.Fresh(id)
}
func (s *Session) Fresh(id string) (Object, error) {
	r, err := s.e.API("GET", s.base+"/objects/"+url.PathEscape(id), url.Values{"format": {"md"}}, nil)
	if err != nil {
		return nil, err
	}
	o, ok := r["object"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("object missing in API response")
	}
	s.objects[id] = o
	return o, nil
}
func (s *Session) Templates(typeID string) ([]Object, error) {
	if t, ok := s.templates[typeID]; ok {
		return t, nil
	}
	t, err := s.List("/types/" + url.PathEscape(typeID) + "/templates")
	if err == nil {
		s.templates[typeID] = t
	}
	return t, err
}
func (s *Session) Plan(objectID string, body Object, context []string, duplicates bool) (*Plan, error) {
	return s.plan(objectID, body, context, duplicates, false)
}

// PlanForRepair is the explicit opt-in to filling missing values on old objects.
// Ordinary partial updates validate their requested fields without restamping
// defaults or inheritance that the user may deliberately have cleared.
func (s *Session) PlanForRepair(objectID string, body Object, context []string) (*Plan, error) {
	return s.plan(objectID, body, context, false, true)
}
func (s *Session) plan(objectID string, body Object, context []string, duplicates, repair bool) (*Plan, error) {
	augment := objectID == "" || repair
	body = Clone(body)
	for _, prop := range Maps(body["properties"]) {
		if k, ok := s.Aliases[String(prop["key"])]; ok {
			prop["key"] = k
		}
	}
	p := &Plan{SpaceID: s.Space, ObjectID: objectID, Body: Clone(body), Expected: Object{}}
	p.Before = Object{}
	if objectID != "" {
		var err error
		p.Before, err = s.Object(objectID)
		if err != nil {
			return nil, err
		}
		if p.Before["archived"] == true {
			return nil, fmt.Errorf("object is archived")
		}
	}
	key := String(body["type_key"])
	if key == "" {
		key = TypeKey(p.Before)
	}
	var candidates []Object
	for _, t := range s.Types {
		if String(t["key"]) == key && t["archived"] != true {
			candidates = append(candidates, t)
		}
	}
	if len(candidates) != 1 {
		p.Issues = append(p.Issues, Issue{Code: "type_ambiguous", Question: "Choose an existing, unique object type key.", Candidates: candidates})
		return p, nil
	}
	// Read the full type, never infer required fields from recommended properties.
	r, err := s.e.API("GET", s.base+"/types/"+url.PathEscape(String(candidates[0]["id"])), nil, nil)
	if err != nil {
		return nil, err
	}
	p.Type, _ = r["type"].(map[string]any)
	if p.Type == nil {
		return nil, fmt.Errorf("type missing in API response")
	}
	policy := s.e.Config.Spaces[s.Space].Types[key]
	if err := s.validatePolicy(policy); err != nil {
		return nil, err
	}
	current := Values(p.Before)
	expected := Clone(current)
	explicit := map[string]bool{}
	for _, prop := range Maps(body["properties"]) {
		k := String(prop["key"])
		if explicit[k] {
			p.Issues = append(p.Issues, Issue{Code: "duplicate_property", Property: k, Question: "Supply each property once."})
		}
		explicit[k] = true
		expected[k] = inputValue(prop)
	}
	// A template is only selected on creation. Updating never replaces a page body.
	allowed := map[string]bool{}
	required := append([]string{}, policy.Required...)
	for _, prop := range Maps(p.Type["properties"]) {
		k := String(prop["key"])
		allowed[k] = true
		if prop["required"] == true {
			required = append(required, k)
		}
	}
	defaults := []Object{}
	if objectID == "" {
		templates, err := s.Templates(String(p.Type["id"]))
		if err != nil {
			return nil, err
		}
		tid := String(body["template_id"])
		if tid == "" {
			tid = policy.TemplateID
		}
		if tid == "" {
			tid = String(p.Type["default_template_id"])
		}
		if tid == "" && s.e.Native != nil {
			n, err := s.e.Native(s.Space, String(p.Type["id"]))
			if err != nil {
				return nil, err
			}
			tid = String(n["default_template_id"])
		}
		if tid == "" && len(templates) == 1 {
			tid = String(templates[0]["id"])
		}
		if tid == "" && len(templates) > 1 {
			p.Issues = append(p.Issues, Issue{Code: "template_ambiguous", Question: "Which template should be used?", Candidates: templates})
		}
		if tid != "" {
			found := false
			for _, t := range templates {
				if String(t["id"]) == tid {
					found = true
				}
			}
			if !found {
				p.Issues = append(p.Issues, Issue{Code: "template_stale", Question: "The selected/default template is not active for this type. Choose an active template.", Candidates: templates})
			} else {
				p.TemplateID = tid
				p.Body["template_id"] = tid
				tr, err := s.e.API("GET", s.base+"/types/"+url.PathEscape(String(p.Type["id"]))+"/templates/"+url.PathEscape(tid), nil, nil)
				if err != nil {
					return nil, err
				}
				p.Template, _ = tr["template"].(map[string]any)
				if p.Template == nil {
					p.Template, _ = tr["object"].(map[string]any)
				}
				if p.Template == nil {
					return nil, fmt.Errorf("template missing in API response")
				}
				generated, err := s.templateGenerated(p.Template, tid)
				if err != nil {
					return nil, err
				}
				p.NativeGenerated = generated
				for _, prop := range Maps(p.Template["properties"]) {
					k := String(prop["key"])
					allowed[k] = true
					if prop["required"] == true {
						required = append(required, k)
					}
					if def := s.Props[k]; def != nil && def["read_only"] != true && !p.NativeGenerated[k] && !Empty(Value(prop)) {
						defaults = append(defaults, prop)
					}
				}
			}
		}
	}
	// Existing objects use their own source template, never the type's current
	// default; adopting a new default is a migration and needs a decision.
	if objectID != "" && s.e.Native != nil {
		n, err := s.e.Native(s.Space, objectID)
		if err != nil {
			return nil, err
		}
		if tid := String(n["template_id"]); tid != "" {
			ts, err := s.Templates(String(p.Type["id"]))
			if err != nil {
				return nil, err
			}
			active := false
			for _, t := range ts {
				if String(t["id"]) == tid {
					active = true
				}
			}
			if active {
				tr, err := s.e.API("GET", s.base+"/types/"+url.PathEscape(String(p.Type["id"]))+"/templates/"+url.PathEscape(tid), nil, nil)
				if err != nil {
					return nil, err
				}
				t, _ := tr["template"].(map[string]any)
				if t == nil {
					t, _ = tr["object"].(map[string]any)
				}
				if t == nil {
					return nil, fmt.Errorf("template missing in API response")
				}
				generated, err := s.templateGenerated(t, tid)
				if err != nil {
					return nil, err
				}
				for _, prop := range Maps(t["properties"]) {
					k := String(prop["key"])
					allowed[k] = true
					if prop["required"] == true {
						required = append(required, k)
					}
					if def := s.Props[k]; augment && def != nil && def["read_only"] != true && !generated[k] && !Empty(Value(prop)) {
						defaults = append(defaults, prop)
					}
				}
			}
		}
	}
	// Workspace defaults override template defaults, explicit caller values win.
	merged := map[string]Object{}
	for _, prop := range append(defaults, policy.Defaults...) {
		k := String(prop["key"])
		if _, ok := s.Props[k]; !ok {
			return nil, fmt.Errorf("configured/template default property %q no longer exists", k)
		}
		merged[k] = prop
	}

	// Automatic inheritance follows only actual object links/context and copies
	// shared reference/tag properties recommended by the destination schema.
	// Text, dates, numbers and booleans require explicit mapping: equal keys alone
	// cannot prove that a deadline or measurement belongs to the child.
	rules := []Inheritance{}
	if augment {
		rules = append(rules, policy.Inherit...)
	}
	automatic := map[string][]string{}
	if augment && (policy.AutoInherit == nil || *policy.AutoInherit) {
		linked := append([]string{}, context...)
		seen := map[string]bool{}
		for _, id := range linked {
			seen[id] = true
		}
		for k, v := range expected {
			def := s.Props[k]
			if def == nil || def["read_only"] == true || !allowed[k] || field(String(def["format"])) != "objects" {
				continue
			}
			for _, id := range ids(v) {
				if !seen[id] {
					seen[id] = true
					linked = append(linked, id)
				}
			}
		}
		configured := map[string]bool{}
		for _, rule := range rules {
			configured[rule.Property] = true
		}
		for _, k := range sortedKeys(allowed) {
			def := s.Props[k]
			if def == nil || def["read_only"] == true || configured[k] || explicit[k] || !Empty(expected[k]) {
				continue
			}
			f := field(String(def["format"]))
			if f != "objects" && f != "select" && f != "multi_select" {
				continue
			}
			if len(linked) > 0 {
				rules = append(rules, Inheritance{Property: k})
				automatic[k] = linked
			}
		}
	}
	for _, rule := range rules {
		if _, ok := s.Props[rule.Property]; !ok {
			return nil, fmt.Errorf("inheritance target property %q does not exist", rule.Property)
		}
		source := rule.Source
		if source == "" {
			source = rule.Property
		}
		refs := context
		if candidates, ok := automatic[rule.Property]; ok {
			refs = candidates
		}
		if rule.Via != "" {
			refs = ids(expected[rule.Via])
		}
		if len(refs) > 100 {
			return nil, fmt.Errorf("inheritance exceeds 100 source objects")
		}
		var values []any
		var sources []string
		for _, id := range refs {
			o, err := s.Object(id)
			if err != nil {
				p.Issues = append(p.Issues, Issue{Code: "inheritance_source_unverified", Property: rule.Property, Question: fmt.Sprintf("Cannot verify linked/context object %s: %v", id, err)})
				continue
			}
			if o["archived"] == true {
				continue
			}
			v := Values(o)[source]
			if Empty(v) {
				continue
			}
			seen := false
			for _, old := range values {
				if equivalent(field(String(s.Props[source]["format"])), old, v) {
					seen = true
				}
			}
			if !seen {
				values = append(values, v)
				sources = append(sources, id)
			}
		}
		if len(values) > 1 {
			issue := Issue{Code: "inheritance_ambiguous", Property: rule.Property, Question: "Linked/context objects disagree. Which value applies?", Candidates: values}
			if explicit[rule.Property] || !Empty(expected[rule.Property]) {
				p.Warnings = append(p.Warnings, issue)
			} else {
				p.Issues = append(p.Issues, issue)
			}
			continue
		}
		if len(values) == 1 {
			if explicit[rule.Property] || !Empty(expected[rule.Property]) {
				if !equal(expected[rule.Property], values[0]) {
					p.Warnings = append(p.Warnings, Issue{Code: "inheritance_conflict", Property: rule.Property, Question: "Existing/explicit value retained; linked value differs.", Candidates: values})
				}
			} else {
				expected[rule.Property] = values[0]
				p.Applied = append(p.Applied, Object{"property": rule.Property, "source_objects": sources})
			}
		}
	}
	for _, k := range sortedKeys(merged) {
		prop := merged[k]
		if augment && !explicit[k] && Empty(expected[k]) {
			expected[k] = Value(prop)
			p.Applied = append(p.Applied, Object{"property": k, "source": "default"})
		}
	}
	for _, c := range policy.Conditions {
		if equal(expected[c.Property], c.Equals) {
			required = append(required, c.Required...)
			for _, prop := range c.Defaults {
				k := String(prop["key"])
				if augment && !explicit[k] && Empty(expected[k]) {
					expected[k] = Value(prop)
					p.Applied = append(p.Applied, Object{"property": k, "source": "conditional_default"})
				}
			}
		}
	}
	for _, k := range required {
		if _, ok := s.Props[k]; !ok {
			return nil, fmt.Errorf("required property %q no longer exists", k)
		}
		if Empty(expected[k]) && !(objectID == "" && p.NativeGenerated[k] && !explicit[k]) {
			p.Issues = append(p.Issues, Issue{Code: "required", Property: k, Question: "Provide a value for the required property."})
		}
	}
	// Only changed properties are sent. Explicit clears, false and zero are preserved.
	var links []Object
	for _, k := range sortedKeys(expected) {
		v := expected[k]
		if !explicit[k] && equal(v, current[k]) {
			continue
		}
		def, ok := s.Props[k]
		if !ok {
			p.Issues = append(p.Issues, Issue{Code: "unknown_property", Property: k, Question: "Choose an active property from this workspace."})
			continue
		}
		if def["read_only"] == true || def["readonly"] == true {
			p.Issues = append(p.Issues, Issue{Code: "read_only", Property: k, Question: "This property is managed by Anytype."})
			continue
		}
		if !allowed[k] {
			p.Warnings = append(p.Warnings, Issue{Code: "local_property", Property: k, Question: "This workspace property is not recommended by the object's type/template; it will remain a local property."})
		}
		f := field(String(def["format"]))
		if err := s.validate(k, f, v, body); err != nil {
			p.Issues = append(p.Issues, Issue{Code: "invalid_property", Property: k, Question: err.Error()})
			continue
		}
		if _, stale := s.allowedTypes(k); stale && !Empty(v) {
			p.Warnings = append(p.Warnings, Issue{Code: "stale_type_restriction", Property: k, Question: "The property's allowed object types no longer exist in this workspace, so links are not restricted. Fix it with property-set-object-types."})
		}
		links = append(links, Object{"key": k, f: v})
		p.Expected[k] = v
	}
	if len(links) > 0 {
		p.Body["properties"] = links
	} else {
		delete(p.Body, "properties")
	}
	if duplicates && objectID == "" {
		if err := s.duplicates(p, policy, expected); err != nil {
			return nil, err
		}
	}
	return p, nil
}
func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// allowedTypes returns the property's type restriction, keeping only
// references that resolve to a type of this workspace. A restriction whose
// types are all gone (deleted type, relation installed before its type) would
// refuse every link although heart enforces nothing; it is reported as stale.
func (s *Session) allowedTypes(k string) ([]string, bool) {
	refs := ids(s.Props[k]["object_types"])
	if len(refs) == 0 {
		return nil, false
	}
	known := map[string]bool{}
	for _, t := range s.Types {
		known[String(t["id"])] = true
		known[String(t["key"])] = true
	}
	var allowed []string
	for _, r := range refs {
		if r != "" && known[r] {
			allowed = append(allowed, r)
		}
	}
	return allowed, len(allowed) == 0
}
func (s *Session) validate(k, f string, v any, body Object) error {
	switch f {
	case "text", "url", "email", "phone":
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s requires a string", k)
		}
	case "number":
		if _, ok := v.(float64); !ok {
			if _, ok := v.(int); !ok {
				return fmt.Errorf("%s requires a finite number", k)
			}
		}
	case "checkbox":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s requires a boolean", k)
		}
	case "date":
		if !Empty(v) {
			d, ok := v.(string)
			if !ok {
				return fmt.Errorf("%s requires an ISO date/time string", k)
			}
			if _, err := time.Parse(time.RFC3339, d); err != nil {
				if _, err := time.Parse("2006-01-02", d); err != nil {
					return fmt.Errorf("%s requires an ISO date/time", k)
				}
			}
		}
	case "objects", "files", "multi_select":
		if v == nil {
			return fmt.Errorf("%s requires an array; use [] to clear", k)
		}
		rv := reflect.ValueOf(v)
		if rv.Kind() != reflect.Slice {
			return fmt.Errorf("%s requires an array", k)
		}
		for i := 0; i < rv.Len(); i++ {
			if _, ok := rv.Index(i).Interface().(string); !ok {
				return fmt.Errorf("%s requires an array of IDs", k)
			}
		}
	case "select":
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s requires one tag ID or empty string", k)
		}
	default:
		return fmt.Errorf("unsupported property format %q", f)
	}
	// Check link field names as well as values: the REST API silently accepts
	// mismatched typed fields on some versions.
	for _, p := range Maps(body["properties"]) {
		if String(p["key"]) != k {
			continue
		}
		count := 0
		for key := range p {
			if key == "key" {
				continue
			}
			count++
			if key != f {
				return fmt.Errorf("%s has format %s; send the %s field", k, f, f)
			}
		}
		if count != 1 {
			return fmt.Errorf("%s needs exactly one typed value", k)
		}
	}
	if f == "objects" || f == "files" || f == "multi_select" {
		max := 0
		switch n := s.Props[k]["max_count"].(type) {
		case int:
			max = n
		case int32:
			max = int(n)
		case float64:
			max = int(n)
		}
		if max > 0 && len(ids(v)) > max {
			return fmt.Errorf("%s accepts at most %d values", k, max)
		}
	}
	if f == "objects" || f == "files" {
		for _, id := range ids(v) {
			o, err := s.Object(id)
			if err != nil {
				return fmt.Errorf("%s: linked object %s cannot be verified: %w", k, id, err)
			}
			if o["archived"] == true {
				return fmt.Errorf("%s links to archived object %s", k, id)
			}
			if allowed, _ := s.allowedTypes(k); len(allowed) > 0 {
				typ, _ := o["type"].(map[string]any)
				match := false
				for _, a := range allowed {
					if a == String(typ["id"]) || a == String(typ["key"]) {
						match = true
					}
				}
				if !match {
					return fmt.Errorf("%s links to an object of a disallowed type", k)
				}
			}
			if f == "files" && !IsFileObject(o) {
				return fmt.Errorf("%s links to a non-file object", k)
			}
		}
	}
	if (f == "select" || f == "multi_select") && !Empty(v) && s.Props[k]["native_only"] != true {
		tags, err := s.List("/properties/" + url.PathEscape(String(s.Props[k]["id"])) + "/tags")
		if err != nil {
			return err
		}
		for _, id := range ids(v) {
			found := false
			for _, t := range tags {
				if String(t["id"]) == id {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("%s: tag %s is not active for this property", k, id)
			}
		}
	}
	return nil
}
func (s *Session) duplicates(p *Plan, policy Policy, expected Object) error {
	name := String(p.Body["name"])
	if strings.TrimSpace(name) == "" && len(policy.DuplicateKeys) == 0 {
		return nil
	}
	// A complete type scan also catches Unicode/case/whitespace variants that
	// text search can miss. No global search: equal names in other spaces are valid.
	var matches []Object
	rows, err := s.List("/objects")
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row["archived"] == true || TypeKey(row) != String(p.Type["key"]) {
			continue
		}
		match := strings.TrimSpace(name) != "" && strings.EqualFold(strings.Join(strings.Fields(String(row["name"])), " "), strings.Join(strings.Fields(name), " "))
		if len(policy.DuplicateKeys) > 0 {
			o, err := s.Object(String(row["id"]))
			if err != nil {
				return err
			}
			values := Values(o)
			match = true
			for _, k := range policy.DuplicateKeys {
				if Empty(expected[k]) || !equivalent(field(String(s.Props[k]["format"])), expected[k], values[k]) {
					match = false
				}
			}
		}
		if match {
			matches = append(matches, Object{"object_id": row["id"], "name": row["name"]})
		}
	}
	if len(matches) > 0 {
		p.Issues = append(p.Issues, Issue{Code: "duplicate", Question: "Existing objects match. Update/link an existing object, or supply a distinct identity before creating another.", Candidates: matches})
	}
	return nil
}

// equivalent accepts REST's expanded references and its canonical date spelling.
func equivalent(f string, want, got any) bool {
	if Empty(want) && Empty(got) {
		return true
	}
	if f == "objects" || f == "files" || f == "select" || f == "multi_select" {
		a, b := ids(want), ids(got)
		if len(a) == 0 && len(b) == 0 {
			return true
		}
		sort.Strings(a)
		sort.Strings(b)
		return reflect.DeepEqual(a, b)
	}
	if f == "date" {
		a, b := String(want), String(got)
		parse := func(s string) (time.Time, error) {
			if len(s) == 10 {
				return time.Parse("2006-01-02", s)
			}
			return time.Parse(time.RFC3339, s)
		}
		x, e := parse(a)
		y, e2 := parse(b)
		return (e == nil && e2 == nil && x.Equal(y)) || a == b
	}
	return equal(want, got)
}
func (s *Session) Verify(p *Plan, id string) (Object, Object) {
	report := Object{"verified": false, "object_id": id}
	o, err := s.Fresh(id)
	if err != nil {
		report["error"] = err.Error()
		return nil, report
	}
	var mismatches []Object
	values := Values(o)
	for _, k := range sortedKeys(p.NativeGenerated) {
		if _, explicit := p.Expected[k]; explicit {
			continue
		}
		v := values[k]
		if Empty(v) {
			mismatches = append(mismatches, Object{"property": k, "reason": "native template did not produce a value"})
			continue
		}
		if err := s.validate(k, field(String(s.Props[k]["format"])), v, Object{}); err != nil {
			mismatches = append(mismatches, Object{"property": k, "reason": err.Error()})
		}
	}
	for _, k := range sortedKeys(p.Expected) {
		if s.Props[k]["native_only"] == true {
			continue // REST does not report it; the native write checked it
		}
		f := field(String(s.Props[k]["format"]))
		if !equivalent(f, p.Expected[k], values[k]) {
			mismatches = append(mismatches, Object{"property": k, "expected": p.Expected[k], "actual": values[k]})
		}
	}
	for _, k := range []string{"name", "type_key", "markdown", "body"} {
		want, ok := p.Body[k]
		if !ok {
			continue
		}
		var got any
		switch k {
		case "type_key":
			got = TypeKey(o)
		case "body", "markdown":
			got = o["markdown"]
			if MarkdownEquivalent(String(want), String(got)) {
				continue
			}
		default:
			got = o[k]
		}
		if !equal(want, got) {
			mismatches = append(mismatches, Object{"field": k, "expected": want, "actual": got})
		}
	}
	if p.ObjectID != "" {
		for _, changed := range s.Changes(p.Before, o) {
			requested := false
			if strings.HasPrefix(changed, "property:") {
				key := strings.TrimPrefix(changed, "property:")
				_, requested = p.Expected[key]
				for _, prop := range Maps(p.Body["properties"]) {
					if String(prop["key"]) == key {
						requested = true
					}
				}
			} else {
				_, requested = p.Body[changed]
				if changed == "name" {
					_, nativeName := p.Expected["name"]
					requested = requested || nativeName
				}
				if changed == "type" {
					_, requested = p.Body["type_key"]
				}
				if changed == "markdown" {
					_, body := p.Body["body"]
					requested = requested || body
				}
			}
			if !requested {
				mismatches = append(mismatches, Object{"field": changed, "reason": "unrequested stored state changed"})
			}
		}
	}
	if requested, has := p.Body["icon"]; has && s.e.Native != nil {
		n, err := s.e.Native(s.Space, id)
		if err != nil {
			report["icon_error"] = err.Error()
		} else if state, ok := n["icon_state"].(map[string]any); ok {
			want, _ := requested.(map[string]any)
			format := String(want["format"])
			var bad bool
			if requested == nil || Empty(want[format]) && (format == "emoji" || format == "file") {
				bad = !Empty(state["emoji"]) || !Empty(state["file"]) || !Empty(state["name"])
			} else if format == "emoji" || format == "file" {
				bad = String(state[format]) != String(want[format])
			}
			if bad {
				mismatches = append(mismatches, Object{"field": "icon", "reason": "stored icon value differs from the explicit request"})
			}
		}
	}
	if p.TemplateID != "" && s.e.Native != nil {
		n, err := s.e.Native(s.Space, id)
		if err != nil {
			report["structure_error"] = err.Error()
		} else if String(n["template_id"]) != p.TemplateID {
			mismatches = append(mismatches, Object{"field": "template_id", "expected": p.TemplateID, "actual": n["template_id"]})
		} else {
			report["template_verified"] = true
			if _, overridden := p.Body["body"]; !overridden {
				tn, err := s.e.Native(s.Space, p.TemplateID)
				if err != nil {
					report["structure_error"] = err.Error()
				} else if !equal(tn["block_shape"], n["block_shape"]) {
					mismatches = append(mismatches, Object{"field": "block_structure", "expected": tn["block_shape"], "actual": n["block_shape"]})
				} else {
					report["structure_verified"] = true
				}
			}
		}
	}
	report["mismatches"] = mismatches
	report["verified"] = len(mismatches) == 0 && report["structure_error"] == nil && report["icon_error"] == nil
	return o, report
}

// CheckRemovals distinguishes an explicit absence from false or zero, both of
// which are valid required values. Used by native set:null operations.
func (s *Session) CheckRemovals(p *Plan, keys []string) {
	policy := s.e.Config.Spaces[s.Space].Types[String(p.Type["key"])]
	required := append([]string{}, policy.Required...)
	for _, prop := range Maps(p.Type["properties"]) {
		if prop["required"] == true {
			required = append(required, String(prop["key"]))
		}
	}
	values := Values(p.Before)
	for k, v := range p.Expected {
		values[k] = v
	}
	for _, c := range policy.Conditions {
		if equal(values[c.Property], c.Equals) {
			required = append(required, c.Required...)
		}
	}
	for _, k := range keys {
		for _, r := range required {
			if k == r {
				p.Issues = append(p.Issues, Issue{Code: "required", Property: k, Question: "This operation removes a required property. Supply a value or change the workspace rule."})
			}
		}
	}
}

// Changes compares the user's stored state, not REST array order or derived
// bookkeeping that a read itself can refresh. It is used before audit repairs.
func (s *Session) Changes(before, after Object) []string {
	var changed []string
	for _, k := range []string{"name", "markdown", "archived", "icon"} {
		if !equal(before[k], after[k]) {
			changed = append(changed, k)
		}
	}
	bt, _ := before["type"].(map[string]any)
	at, _ := after["type"].(map[string]any)
	if String(bt["id"]) != String(at["id"]) || String(bt["key"]) != String(at["key"]) {
		changed = append(changed, "type")
	}
	a, b := Values(before), Values(after)
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	for _, k := range sortedKeys(keys) {
		def := s.Props[k]
		if def != nil && def["read_only"] == true {
			continue
		}
		f := field(String(def["format"]))
		if !equivalent(f, a[k], b[k]) {
			changed = append(changed, "property:"+k)
		}
	}
	return changed
}

// Native placeholders depend on Anytype's creation context. Never replace
// them with literal template values or recompute them later during repair.
func (s *Session) templateGenerated(t Object, id string) (map[string]bool, error) {
	generated := map[string]bool{}
	if s.e.Native != nil {
		n, err := s.e.Native(s.Space, id)
		if err != nil {
			return nil, err
		}
		for _, key := range ids(n["dynamic_properties"]) {
			if canonical, ok := s.Aliases[key]; ok {
				generated[canonical] = true
			}
		}
	}
	for _, p := range Maps(t["properties"]) {
		f := field(String(p["format"]))
		if f == "objects" {
			for _, ref := range ids(Value(p)) {
				if ref == id {
					generated[String(p["key"])] = true
				}
			}
		}
	}
	return generated, nil
}

// PendingProperties is used once after creation: Anytype merges multi-value
// template properties with explicit input, so a validated explicit clear or
// replacement may need an exact PATCH after the object exists.
func (s *Session) PendingProperties(p *Plan, stored Object) []Object {
	values := Values(stored)
	out := []Object{}
	for _, key := range sortedKeys(p.Expected) {
		f := field(String(s.Props[key]["format"]))
		if !equivalent(f, p.Expected[key], values[key]) {
			out = append(out, Object{"key": key, f: p.Expected[key]})
		}
	}
	return out
}
