package anytypefiles

import "testing"

func TestBundledPropertyDefinition(t *testing.T) {
	def, ok := BundledPropertyDefinition("starred")
	if !ok || def["format"] != "checkbox" || def["read_only"] != false || def["native_only"] != true {
		t.Fatalf("starred: %v %v", def, ok)
	}
	def, ok = BundledPropertyDefinition("linkedProjects")
	if !ok || def["format"] != "objects" || len(def["object_types"].([]string)) != 1 || def["object_types"].([]string)[0] != "project" {
		t.Fatalf("linkedProjects: %v %v", def, ok)
	}
	if _, ok := BundledPropertyDefinition("no_such_relation_key"); ok {
		t.Fatal("unknown key described")
	}
}
