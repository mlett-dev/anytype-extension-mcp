package quality

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

type fixture struct {
	schema    map[string][]Object
	types     map[string][]Object
	templates map[string][]Object
	objects   map[string]map[string]Object
	native    map[string]Object
	writes    int
	reads     int
}

func newFixture() *fixture {
	return &fixture{schema: map[string][]Object{}, types: map[string][]Object{}, templates: map[string][]Object{}, objects: map[string]map[string]Object{}, native: map[string]Object{}}
}
func def(key, f string) Object {
	return Object{"id": "property-" + key, "key": key, "name": key, "format": f}
}
func obj(id, typ, name string, props ...Object) Object {
	return Object{"id": id, "name": name, "type": Object{"id": "type-" + typ, "key": typ}, "properties": props}
}
func (f *fixture) api(method, path string, q url.Values, body any) (Object, error) {
	if method != "GET" {
		f.writes++
		return nil, fmt.Errorf("unexpected write in planning")
	}
	f.reads++
	parts := strings.Split(strings.TrimPrefix(path, "/v1/spaces/"), "/")
	space := parts[0]
	tail := strings.Join(parts[1:], "/")
	envelope := func(rows []Object) Object { return Object{"data": rows, "pagination": Object{"has_more": false}} }
	if tail == "properties" {
		return envelope(f.schema[space]), nil
	}
	if tail == "types" {
		return envelope(f.types[space]), nil
	}
	if tail == "objects" {
		var rows []Object
		for _, o := range f.objects[space] {
			rows = append(rows, o)
		}
		return envelope(rows), nil
	}
	if len(parts) == 3 && parts[1] == "types" {
		for _, t := range f.types[space] {
			if String(t["id"]) == parts[2] {
				return Object{"type": t}, nil
			}
		}
	}
	if len(parts) == 4 && parts[1] == "types" && parts[3] == "templates" {
		return envelope(f.templates[space+"/"+parts[2]]), nil
	}
	if len(parts) == 5 && parts[3] == "templates" {
		for _, t := range f.templates[space+"/"+parts[2]] {
			if String(t["id"]) == parts[4] {
				return Object{"template": t}, nil
			}
		}
	}
	if len(parts) == 3 && parts[1] == "objects" {
		if o := f.objects[space][parts[2]]; o != nil {
			return Object{"object": o}, nil
		}
	}
	if len(parts) == 4 && parts[1] == "properties" && parts[3] == "tags" {
		return envelope([]Object{{"id": "tag-one"}, {"id": "tag-two"}}), nil
	}
	return nil, fmt.Errorf("not found: %s", path)
}
func (f *fixture) engine(c Config) *Engine {
	return &Engine{API: f.api, Config: c, Native: func(space, id string) (Object, error) {
		if n := f.native[space+"/"+id]; n != nil {
			return n, nil
		}
		return Object{}, nil
	}}
}
func (f *fixture) addSpace(space, typ string, defs ...Object) {
	f.schema[space] = defs
	f.types[space] = []Object{{"id": "type-" + typ, "key": typ, "properties": defs}}
	f.objects[space] = map[string]Object{}
}
func open(t *testing.T, e *Engine, space string) *Session {
	t.Helper()
	s, err := e.Open(space)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func has(p *Plan, code string) bool {
	for _, i := range p.Issues {
		if i.Code == code {
			return true
		}
	}
	return false
}
func TestDifferentWorkspacesKeepTheirModels(t *testing.T) {
	f := newFixture()
	f.addSpace("alpha", "record", def("weight", "number"))
	f.addSpace("beta", "reading", def("author", "text"), def("complete", "checkbox"))
	f.addSpace("gamma", "lesson", def("subject", "objects"))
	f.templates["alpha/type-record"] = []Object{{"id": "template-record", "properties": []Object{{"key": "weight", "format": "number", "number": 12.0}}, "markdown": "## Measurements"}}
	e := f.engine(Config{Spaces: map[string]Workspace{"beta": {Types: map[string]Policy{"reading": {Required: []string{"author"}, Defaults: []Object{{"key": "complete", "checkbox": false}}}}}}})
	p, err := open(t, e, "alpha").Plan("", Object{"type_key": "record", "name": "A"}, nil, true)
	if err != nil || !p.Ready() || p.TemplateID != "template-record" || p.Expected["weight"] != 12.0 {
		t.Fatalf("alpha: %+v %v", p, err)
	}
	p, err = open(t, e, "beta").Plan("", Object{"type_key": "reading", "name": "B"}, nil, true)
	if err != nil || !has(p, "required") || p.Expected["complete"] != false {
		t.Fatalf("beta: %+v %v", p, err)
	}
	p, err = open(t, e, "gamma").Plan("", Object{"type_key": "lesson", "name": "C"}, nil, true)
	if err != nil || !p.Ready() || len(p.Expected) != 0 {
		t.Fatalf("gamma optional fields: %+v %v", p, err)
	}
	if f.writes != 0 {
		t.Fatal("planning wrote data")
	}
}
func TestTemplateAmbiguityAndStaleDefaults(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry")
	f.templates["a/type-entry"] = []Object{{"id": "one"}, {"id": "two"}}
	e := f.engine(Config{})
	p, err := open(t, e, "a").Plan("", Object{"type_key": "entry"}, nil, false)
	if err != nil || !has(p, "template_ambiguous") {
		t.Fatalf("%+v %v", p, err)
	}
	f.native["a/type-entry"] = Object{"default_template_id": "two"}
	p, err = open(t, e, "a").Plan("", Object{"type_key": "entry"}, nil, false)
	if err != nil || !p.Ready() || p.TemplateID != "two" {
		t.Fatalf("native default: %+v %v", p, err)
	}
	f.native["a/type-entry"] = Object{"default_template_id": "gone"}
	p, err = open(t, e, "a").Plan("", Object{"type_key": "entry"}, nil, false)
	if err != nil || !has(p, "template_stale") {
		t.Fatalf("stale: %+v %v", p, err)
	}
	p, err = open(t, e, "a").Plan("", Object{"type_key": "entry", "template_id": "one"}, nil, false)
	if err != nil || !p.Ready() || p.TemplateID != "one" {
		t.Fatalf("explicit: %+v %v", p, err)
	}
}
func TestInheritanceRequiresAgreementAndPreservesExplicitValues(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("parent", "objects"), def("category", "text"))
	f.objects["a"]["p1"] = obj("p1", "entry", "P1", Object{"key": "category", "text": "A"})
	f.objects["a"]["p2"] = obj("p2", "entry", "P2", Object{"key": "category", "text": "B"})
	e := f.engine(Config{Spaces: map[string]Workspace{"a": {Types: map[string]Policy{"entry": {Inherit: []Inheritance{{Property: "category", Via: "parent"}}}}}}})
	input := Object{"type_key": "entry", "properties": []Object{{"key": "parent", "objects": []string{"p1"}}}}
	p, err := open(t, e, "a").Plan("", input, nil, false)
	if err != nil || !p.Ready() || p.Expected["category"] != "A" {
		t.Fatalf("inherited: %+v %v", p, err)
	}
	input["properties"] = []Object{{"key": "parent", "objects": []string{"p1", "p2"}}}
	p, err = open(t, e, "a").Plan("", input, nil, false)
	if err != nil || !has(p, "inheritance_ambiguous") {
		t.Fatalf("ambiguous: %+v %v", p, err)
	}
	input["properties"] = []Object{{"key": "parent", "objects": []string{"p1"}}, {"key": "category", "text": "explicit"}}
	p, err = open(t, e, "a").Plan("", input, nil, false)
	if err != nil || p.Expected["category"] != "explicit" || len(p.Warnings) == 0 {
		t.Fatalf("explicit: %+v %v", p, err)
	}
}
func TestRequiredConditionalAndExplicitClears(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("enabled", "checkbox"), def("count", "number"), def("text", "text"))
	e := f.engine(Config{Spaces: map[string]Workspace{"a": {Types: map[string]Policy{"entry": {Defaults: []Object{{"key": "count", "number": 5}}, Conditions: []Condition{{Property: "enabled", Equals: true, Required: []string{"text"}}}}}}}})
	p, err := open(t, e, "a").Plan("", Object{"type_key": "entry", "properties": []Object{{"key": "count", "number": 0}, {"key": "enabled", "checkbox": false}, {"key": "text", "text": ""}}}, nil, false)
	if err != nil || !p.Ready() || p.Expected["count"] != float64(0) || p.Expected["enabled"] != false || p.Expected["text"] != "" {
		t.Fatalf("clears: %+v %v", p, err)
	}
	p, err = open(t, e, "a").Plan("", Object{"type_key": "entry", "properties": []Object{{"key": "enabled", "checkbox": true}}}, nil, false)
	if err != nil || !has(p, "required") {
		t.Fatalf("conditional: %+v %v", p, err)
	}
}
func TestValidationRejectsInvalidTypesAndBrokenLinks(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("link", "objects"), def("count", "number"), def("tag", "select"), def("date", "date"))
	e := f.engine(Config{})
	for _, link := range []Object{{"key": "count", "number": "12"}, {"key": "count", "text": "12"}, {"key": "link", "objects": []any{12}}, {"key": "link", "objects": []string{"missing"}}, {"key": "tag", "select": "missing-tag"}, {"key": "date", "date": "yesterday"}, {"key": "unknown", "text": "x"}} {
		p, err := open(t, e, "a").Plan("", Object{"type_key": "entry", "properties": []Object{link}}, nil, false)
		if err != nil || p.Ready() {
			t.Fatalf("accepted invalid %v: %+v %v", link, p, err)
		}
	}
}
func TestDuplicatesAreScopedToSpaceAndType(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry")
	f.addSpace("b", "entry")
	f.objects["a"]["existing"] = obj("existing", "entry", "  Example   NAME ")
	p, err := open(t, f.engine(Config{}), "a").Plan("", Object{"type_key": "entry", "name": "example name"}, nil, true)
	if err != nil || !has(p, "duplicate") {
		t.Fatalf("duplicate: %+v %v", p, err)
	}
	p, err = open(t, f.engine(Config{}), "b").Plan("", Object{"type_key": "entry", "name": "example name"}, nil, true)
	if err != nil || !p.Ready() {
		t.Fatalf("cross-space: %+v %v", p, err)
	}
}
func TestExistingObjectsUseOriginalTemplateWithoutReplacingBody(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("text", "text"))
	f.objects["a"]["id"] = obj("id", "entry", "Edited")
	f.objects["a"]["id"]["markdown"] = "User content"
	f.native["a/id"] = Object{"template_id": "old"}
	f.native["a/type-entry"] = Object{"default_template_id": "new"}
	f.templates["a/type-entry"] = []Object{{"id": "old", "properties": []Object{{"key": "text", "text": "old default"}}}, {"id": "new", "properties": []Object{{"key": "text", "text": "new default"}}}}
	p, err := open(t, f.engine(Config{}), "a").PlanForRepair("id", Object{}, nil)
	if err != nil || !p.Ready() || p.Expected["text"] != "old default" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, ok := p.Body["body"]; ok {
		t.Fatal("update would replace body")
	}
	if _, ok := p.Body["template_id"]; ok {
		t.Fatal("update would reapply template")
	}
}
func TestVerificationReadsActualValuesAndStructure(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("count", "number"))
	f.objects["a"]["id"] = obj("id", "entry", "Name", Object{"key": "count", "number": float64(3)})
	e := f.engine(Config{})
	s := open(t, e, "a")
	p := &Plan{Body: Object{"name": "Name", "type_key": "entry"}, Expected: Object{"count": float64(5)}}
	_, v := s.Verify(p, "id")
	if v["verified"] != false {
		t.Fatalf("false success: %v", v)
	}
	p.Expected["count"] = float64(3)
	_, v = s.Verify(p, "id")
	if v["verified"] != true {
		t.Fatalf("match: %v", v)
	}
	p.TemplateID = "template"
	f.native["a/id"] = Object{"template_id": "template", "block_shape": []any{"paragraph"}}
	f.native["a/template"] = Object{"block_shape": []any{"heading"}}
	_, v = s.Verify(p, "id")
	if v["verified"] != false {
		t.Fatal("missing template blocks accepted")
	}
}
func TestExpandedReferencesCompareAsIDs(t *testing.T) {
	if !equivalent("objects", []string{"b", "a"}, []any{Object{"id": "a"}, Object{"id": "b"}}) {
		t.Fatal("expanded objects")
	}
	if !equivalent("select", "tag-one", Object{"id": "tag-one"}) {
		t.Fatal("expanded tag")
	}
	if !equivalent("date", "2026-01-01", "2026-01-01T00:00:00Z") {
		t.Fatal("canonical date")
	}
}
func TestPlanningDoesNotMutateCallerInput(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("text", "text"))
	input := Object{"type_key": "entry", "properties": []Object{{"key": "property-text", "text": "x"}}}
	before := Clone(input)
	p, err := open(t, f.engine(Config{}), "a").Plan("", input, nil, false)
	if err != nil || !p.Ready() {
		t.Fatalf("%v %v", p, err)
	}
	if !reflect.DeepEqual(Clone(input), before) {
		t.Fatal("mutated input")
	}
}
func TestSchemaFailureFailsClosedAndPaginationCannotSilentlyStop(t *testing.T) {
	calls := 0
	e := &Engine{API: func(method, path string, q url.Values, body any) (Object, error) {
		calls++
		return Object{"data": []Object{}, "pagination": Object{"has_more": true}}, nil
	}}
	if _, err := e.Open("space"); err == nil {
		t.Fatal("accepted incomplete schema")
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestAutomaticInheritanceFollowsActualLinksWithoutCopyingScalars(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("parent", "objects"), def("area", "objects"), def("deadline", "date"))
	f.objects["a"]["p"] = obj("p", "entry", "Parent", Object{"key": "area", "objects": []string{"area-object"}}, Object{"key": "deadline", "date": "2026-02-01"})
	f.objects["a"]["area-object"] = obj("area-object", "entry", "Area")
	p, err := open(t, f.engine(Config{}), "a").Plan("", Object{"type_key": "entry", "properties": []Object{{"key": "parent", "objects": []string{"p"}}}}, nil, false)
	if err != nil || !p.Ready() || len(ids(p.Expected["area"])) != 1 || p.Expected["deadline"] != nil {
		t.Fatalf("automatic: %+v %v", p, err)
	}
	disabled := false
	e := f.engine(Config{Spaces: map[string]Workspace{"a": {Types: map[string]Policy{"entry": {AutoInherit: &disabled}}}}})
	p, err = open(t, e, "a").Plan("", Object{"type_key": "entry", "properties": []Object{{"key": "parent", "objects": []string{"p"}}}}, nil, false)
	if err != nil || !p.Ready() || p.Expected["area"] != nil {
		t.Fatalf("opt out: %+v %v", p, err)
	}
}
func TestNativeConstraintsAndRequiredRemoval(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("parent", "objects"), def("flag", "checkbox"))
	f.objects["a"]["p"] = obj("p", "other", "Parent")
	f.objects["a"]["id"] = obj("id", "entry", "Existing")
	f.native["a/"] = Object{"properties": []Object{{"key": "parent", "object_types": []string{"entry"}, "max_count": 1}}}
	e := f.engine(Config{Spaces: map[string]Workspace{"a": {Types: map[string]Policy{"entry": {Required: []string{"flag"}}}}}})
	session := open(t, e, "a")
	p, err := session.Plan("id", Object{"properties": []Object{{"key": "flag", "checkbox": false}, {"key": "parent", "objects": []string{"p"}}}}, nil, false)
	if err != nil || !has(p, "invalid_property") {
		t.Fatalf("accepted wrong type: %+v %v", p, err)
	}
	p, err = session.Plan("id", Object{"properties": []Object{{"key": "flag", "checkbox": false}}}, nil, false)
	if err != nil || !p.Ready() {
		t.Fatalf("false must be valid: %+v %v", p, err)
	}
	session.CheckRemovals(p, []string{"flag"})
	if !has(p, "required") {
		t.Fatal("required checkbox removed")
	}
}

func TestInheritanceOverridesFallbackWithoutOverridingExplicitValues(t *testing.T) {
	f := newFixture()
	f.addSpace("s", "entry", def("parent", "objects"), def("category", "text"))
	f.objects["s"]["p"] = obj("p", "entry", "Parent", Object{"key": "category", "text": "inherited"})
	e := f.engine(Config{Spaces: map[string]Workspace{"s": {Types: map[string]Policy{"entry": {Defaults: []Object{{"key": "category", "text": "fallback"}}, Inherit: []Inheritance{{Property: "category", Via: "parent"}}}}}}})
	p, err := open(t, e, "s").Plan("", Object{"type_key": "entry", "properties": []Object{{"key": "parent", "objects": []string{"p"}}}}, nil, false)
	if err != nil || !p.Ready() || p.Expected["category"] != "inherited" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestRepairSnapshotIgnoresPropertyOrderAndDerivedReadMetadata(t *testing.T) {
	f := newFixture()
	f.addSpace("s", "entry", def("a", "text"), def("b", "text"), def("derived", "date"))
	f.native["s/"] = Object{"properties": []Object{{"key": "derived", "read_only": true}}}
	session := open(t, f.engine(Config{}), "s")
	before := obj("id", "entry", "Name", Object{"key": "a", "text": "A"}, Object{"key": "b", "text": "B"}, Object{"key": "derived", "date": "2026-01-01"})
	after := obj("id", "entry", "Name", Object{"key": "derived", "date": "2026-01-02"}, Object{"key": "b", "text": "B"}, Object{"key": "a", "text": "A"})
	if changed := session.Changes(before, after); len(changed) != 0 {
		t.Fatalf("false concurrent edit: %v", changed)
	}
	after["properties"] = []Object{{"key": "a", "text": "changed"}, {"key": "b", "text": "B"}}
	if changed := session.Changes(before, after); len(changed) != 1 || changed[0] != "property:a" {
		t.Fatalf("missed real edit: %v", changed)
	}
}

func TestNativeTemplatePlaceholdersAreNotInventedOrRepairedWithNewContext(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("date", "date"))
	f.templates["a/type-entry"] = []Object{{"id": "template", "properties": []Object{{"key": "date", "format": "date", "date": "2020-01-01"}}}}
	f.native["a/template"] = Object{"dynamic_properties": []string{"date"}}
	e := f.engine(Config{Spaces: map[string]Workspace{"a": {Types: map[string]Policy{"entry": {Required: []string{"date"}}}}}})
	session := open(t, e, "a")
	p, err := session.Plan("", Object{"type_key": "entry"}, nil, false)
	if err != nil || !p.Ready() || !p.NativeGenerated["date"] || len(Maps(p.Body["properties"])) != 0 {
		t.Fatalf("placeholder was guessed/rewritten: %+v %v", p, err)
	}
	f.objects["a"]["id"] = obj("id", "entry", "Existing")
	f.native["a/id"] = Object{"template_id": "template"}
	_, v := session.Verify(p, "id")
	if v["verified"] != false {
		t.Fatal("missing native value accepted")
	}
	repair, err := session.PlanForRepair("id", Object{}, nil)
	if err != nil || !has(repair, "required") || len(Maps(repair.Body["properties"])) != 0 {
		t.Fatalf("historical context fabricated: %+v %v", repair, err)
	}
}

// fileObj is a file object as REST v1 returns it: every file layout is reported
// as "basic", only the type key tells a file from a page.
func fileObj(id, typ string) Object {
	o := obj(id, typ, id)
	o["layout"] = "basic"
	o["archived"] = false
	return o
}
func TestFilePropertiesAcceptRealFileObjects(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("media", "files"))
	f.objects["a"]["id"] = obj("id", "entry", "Existing", Object{"key": "media", "files": []string{"pdf"}})
	for _, typ := range []string{"file", "image", "audio", "video"} {
		f.objects["a"][typ] = fileObj(typ, typ)
	}
	f.objects["a"]["pdf"] = fileObj("pdf", "file")
	page := fileObj("page", "page")
	f.objects["a"]["page"] = page
	archived := fileObj("old", "image")
	archived["archived"] = true
	f.objects["a"]["old"] = archived
	s := open(t, f.engine(Config{}), "a")
	plan := func(v any) *Plan {
		t.Helper()
		p, err := s.Plan("id", Object{"properties": []Object{{"key": "media", "files": v}}}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Several at once, every file kind, the stored link kept (what "add" sends).
	if p := plan([]string{"pdf", "file", "image", "audio", "video"}); !p.Ready() || !equivalent("files", p.Expected["media"], []string{"video", "audio", "image", "file", "pdf"}) {
		t.Fatalf("files rejected: %+v", p.Issues)
	}
	// Clearing is valid.
	if p := plan([]string{}); !p.Ready() {
		t.Fatalf("clear rejected: %+v", p.Issues)
	}
	// Pages, archived files and unknown IDs stay rejected, also next to valid files.
	for _, bad := range [][]string{{"page"}, {"pdf", "page"}, {"old"}, {"missing"}} {
		if p := plan(bad); p.Ready() || !has(p, "invalid_property") {
			t.Fatalf("accepted %v: %+v", bad, p)
		}
	}
}

func TestPartialUpdateDoesNotReapplyDefaultsOrInheritance(t *testing.T) {
	f := newFixture()
	f.addSpace("s", "entry", def("text", "text"), def("parent", "objects"), def("area", "objects"))
	f.objects["s"]["id"] = obj("id", "entry", "Existing", Object{"key": "text", "text": ""}, Object{"key": "parent", "objects": []string{"p"}})
	f.objects["s"]["p"] = obj("p", "entry", "Parent", Object{"key": "area", "objects": []string{"a"}})
	f.objects["s"]["a"] = obj("a", "entry", "Area")
	e := f.engine(Config{Spaces: map[string]Workspace{"s": {Types: map[string]Policy{"entry": {Defaults: []Object{{"key": "text", "text": "default"}}}}}}})
	session := open(t, e, "s")
	p, err := session.Plan("id", Object{"name": "Renamed"}, nil, false)
	if err != nil || !p.Ready() || len(Maps(p.Body["properties"])) != 0 {
		t.Fatalf("partial update restamped values: %+v %v", p, err)
	}
	repair, err := session.PlanForRepair("id", Object{}, nil)
	if err != nil || !repair.Ready() || len(Maps(repair.Body["properties"])) != 2 {
		t.Fatalf("explicit repair no longer fills missing values: %+v %v", repair, err)
	}
}
func TestVerificationRejectsLostOmittedState(t *testing.T) {
	f := newFixture()
	f.addSpace("s", "entry", def("text", "text"))
	f.objects["s"]["id"] = obj("id", "entry", "Before", Object{"key": "text", "text": "keep"})
	f.objects["s"]["id"]["icon"] = Object{"format": "emoji", "emoji": "📘"}
	session := open(t, f.engine(Config{}), "s")
	p, err := session.Plan("id", Object{"name": "After"}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	f.objects["s"]["id"] = obj("id", "entry", "After")
	_, verification := session.Verify(p, "id")
	if verification["verified"] == true {
		t.Fatal("lost omitted property/icon reported as success")
	}
}
func TestMarkdownExportNormalizationAndMeaningfulChanges(t *testing.T) {
	if !MarkdownEquivalent("## Heading\n\nText.", "   \n## Heading   \nText.   \n") {
		t.Fatal("export whitespace false negative")
	}
	if MarkdownEquivalent("## Heading\nText A", "## Heading\nText B") {
		t.Fatal("changed text accepted")
	}
	if MarkdownEquivalent("```\n  code\n```", "```\ncode\n```") {
		t.Fatal("code whitespace ignored")
	}
}

func TestNativePropertyRemovalIsARequestedChange(t *testing.T) {
	f := newFixture()
	f.addSpace("s", "entry", def("text", "text"))
	f.objects["s"]["id"] = obj("id", "entry", "Name", Object{"key": "text", "text": "remove me"})
	session := open(t, f.engine(Config{}), "s")
	p, err := session.Plan("id", Object{"properties": []Object{{"key": "text", "text": ""}}}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	delete(p.Expected, "text") // native set:null is verified as removed by gRPC.
	f.objects["s"]["id"] = obj("id", "entry", "Name")
	_, v := session.Verify(p, "id")
	if v["verified"] != true {
		t.Fatalf("explicit native removal falsely reported as collateral loss: %v", v)
	}
}
func TestExactRequestedIconValueIsVerified(t *testing.T) {
	f := newFixture()
	f.addSpace("s", "entry")
	f.objects["s"]["id"] = obj("id", "entry", "Name")
	f.native["s/id"] = Object{"icon_state": Object{"emoji": "📘"}}
	session := open(t, f.engine(Config{}), "s")
	p := &Plan{Body: Object{"icon": Object{"format": "emoji", "emoji": "🎯"}}, Expected: Object{}}
	_, v := session.Verify(p, "id")
	if v["verified"] != false {
		t.Fatal("same format with wrong emoji accepted")
	}
}

func TestCreationMakesExplicitTemplateReplacementExact(t *testing.T) {
	f := newFixture()
	f.addSpace("s", "entry", def("link", "objects"))
	session := open(t, f.engine(Config{}), "s")
	p := &Plan{Expected: Object{"link": []string{"new"}}}
	pending := session.PendingProperties(p, obj("id", "entry", "Name", Object{"key": "link", "objects": []string{"old", "new"}}))
	if len(pending) != 1 || len(ids(pending[0]["objects"])) != 1 || ids(pending[0]["objects"])[0] != "new" {
		t.Fatalf("template merge was not replaced with the explicit request: %v", pending)
	}
	p.Expected["link"] = []string{}
	pending = session.PendingProperties(p, obj("id", "entry", "Name", Object{"key": "link", "objects": []string{"old"}}))
	if len(pending) != 1 || len(ids(pending[0]["objects"])) != 0 {
		t.Fatal("explicit empty list not preserved")
	}
}

func TestFourIndependentReferenceRolesAreInheritedWithoutDomainRules(t *testing.T) {
	f := newFixture()
	keys := []string{"region_ref", "section_ref", "responsible_ref", "initiative_ref"}
	defs := []Object{def("parent_ref", "objects")}
	props := []Object{}
	for i, key := range keys {
		defs = append(defs, def(key, "objects"))
		id := fmt.Sprintf("target-%d", i)
		props = append(props, Object{"key": key, "objects": []string{id}})
	}
	f.addSpace("s", "entry", defs...)
	for i := range keys {
		id := fmt.Sprintf("target-%d", i)
		f.objects["s"][id] = obj(id, "entry", id)
	}
	f.objects["s"]["parent"] = obj("parent", "entry", "Parent", props...)
	f.objects["s"]["explicit"] = obj("explicit", "entry", "Explicit")
	input := Object{"type_key": "entry", "properties": []Object{{"key": "parent_ref", "objects": []string{"parent"}}, {"key": "responsible_ref", "objects": []string{"explicit"}}}}
	p, err := open(t, f.engine(Config{}), "s").Plan("", input, nil, false)
	if err != nil || !p.Ready() {
		t.Fatalf("plan: %+v %v", p, err)
	}
	for i, key := range keys {
		want := fmt.Sprintf("target-%d", i)
		if key == "responsible_ref" {
			want = "explicit"
		}
		if !equal(p.Expected[key], []string{want}) {
			t.Fatalf("role %s: %v", key, p.Expected[key])
		}
	}
}

// A bundled relation the space index does not hold (starred) is absent from
// REST's property list, yet the native path writes it. 0.50.0 refused it as
// unknown; registered from the bundle it is validated and verified natively.
func TestBundledNativePropertyIsValidatedNotRefused(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("text", "text"))
	f.objects["a"]["id"] = obj("id", "entry", "Existing")
	s := open(t, f.engine(Config{}), "a")
	p, err := s.Plan("id", Object{"properties": []Object{{"key": "starred", "checkbox": true}}}, nil, false)
	if err != nil || !has(p, "unknown_property") {
		t.Fatalf("unregistered key accepted: %+v %v", p, err)
	}
	s.RegisterNative(Object{"key": "starred", "format": "checkbox", "read_only": false})
	s.RegisterNative(Object{"key": "locked", "format": "checkbox", "read_only": true})
	p, err = s.Plan("id", Object{"properties": []Object{{"key": "starred", "checkbox": true}}}, nil, false)
	if err != nil || !p.Ready() {
		t.Fatalf("bundled key refused: %+v %v", p, err)
	}
	if _, v := s.Verify(p, "id"); v["verified"] != true {
		t.Fatalf("REST cannot read it back, so REST verification must not fail it: %v", v)
	}
	if p, _ := s.Plan("id", Object{"properties": []Object{{"key": "starred", "text": "x"}}}, nil, false); p.Ready() {
		t.Fatal("wrong format accepted for a bundled key")
	}
	if p, _ := s.Plan("id", Object{"properties": []Object{{"key": "locked", "checkbox": true}}}, nil, false); !has(p, "read_only") {
		t.Fatalf("read-only bundled key accepted: %+v", p.Issues)
	}
	s.RegisterNative(Object{"key": "text", "format": "number"})
	if s.Props["text"]["format"] != "text" {
		t.Fatal("RegisterNative overwrote a listed property")
	}
}

// Removing an icon is a requested change; the plan body must keep saying so
// after the write path drops "icon" from the REST payload (0.51.0 passed the
// plan's own body and lost it, reporting "unrequested stored state changed").
func TestRequestedIconRemovalVerifiesAndUnrequestedChangeDoesNot(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("text", "text"))
	f.objects["a"]["id"] = obj("id", "entry", "Name")
	f.objects["a"]["id"]["icon"] = Object{"format": "emoji", "emoji": "🧪"}
	s := open(t, f.engine(Config{}), "a")
	// The API hands out a fresh object on every read; so does this.
	withoutIcon := func() {
		f.objects["a"]["id"] = Clone(f.objects["a"]["id"])
		f.objects["a"]["id"]["icon"] = nil
		delete(s.objects, "id")
	}
	p, err := s.Plan("id", Object{"icon": nil}, nil, false)
	if err != nil || !p.Ready() {
		t.Fatalf("%+v %v", p, err)
	}
	withoutIcon()
	if _, v := s.Verify(p, "id"); v["verified"] != true {
		t.Fatalf("requested removal reported as failure: %v", v)
	}
	f.objects["a"]["id"] = Clone(f.objects["a"]["id"])
	f.objects["a"]["id"]["icon"] = Object{"format": "emoji", "emoji": "🧪"}
	delete(s.objects, "id")
	p, _ = s.Plan("id", Object{"name": "Name"}, nil, false)
	withoutIcon()
	if _, v := s.Verify(p, "id"); v["verified"] != false {
		t.Fatalf("unrequested icon loss accepted: %v", v)
	}
}

// A type restriction whose only type does not exist in the workspace refused
// every link (seen live: a bundled relation pointing at an uninstalled type).
// It is now a warning; a restriction that resolves is still enforced.
func TestStaleTypeRestrictionWarnsAndValidOneIsEnforced(t *testing.T) {
	f := newFixture()
	f.addSpace("a", "entry", def("parent", "objects"))
	f.types["a"] = append(f.types["a"], Object{"id": "type-project", "key": "project"})
	f.objects["a"]["id"] = obj("id", "entry", "Existing")
	f.objects["a"]["page"] = obj("page", "page", "Page")
	f.objects["a"]["proj"] = obj("proj", "project", "Project")
	link := func(target string) *Plan {
		t.Helper()
		p, err := open(t, f.engine(Config{}), "a").Plan("id", Object{"properties": []Object{{"key": "parent", "objects": []string{target}}}}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	f.native["a/"] = Object{"properties": []Object{{"key": "parent", "object_types": []string{"bafyreigone"}}}}
	p := link("page")
	warned := false
	for _, w := range p.Warnings {
		warned = warned || w.Code == "stale_type_restriction"
	}
	if !p.Ready() || !warned {
		t.Fatalf("stale restriction blocked or went unreported: %+v", p)
	}
	f.native["a/"] = Object{"properties": []Object{{"key": "parent", "object_types": []string{"bafyreigone", "project"}}}}
	if p := link("page"); p.Ready() {
		t.Fatal("resolvable restriction not enforced")
	}
	if p := link("proj"); !p.Ready() {
		t.Fatalf("allowed type refused: %+v", p.Issues)
	}
}
