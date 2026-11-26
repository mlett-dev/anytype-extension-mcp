package anytypefiles

import (
	"reflect"
	"testing"
)

func TestQualityShapeIgnoresManagedHeaderButKeepsBodyHierarchy(t *testing.T) {
	template := []BlockInfo{{ID: "root", ChildrenIDs: []string{"header", "heading", "row"}}, {ID: "header", Kind: "layout", Style: "header", ChildrenIDs: []string{"title", "featured"}}, {ID: "title", Kind: "text", Style: "title"}, {ID: "featured", Kind: "other"}, {ID: "heading", Kind: "text", Style: "header2"}, {ID: "row", Kind: "layout", Style: "row", ChildrenIDs: []string{"text"}}, {ID: "text", Kind: "text", Style: "paragraph"}}
	actual := append([]BlockInfo{}, template...)
	actual[1].ChildrenIDs = []string{"title", "description", "featured"}
	actual = append(actual, BlockInfo{ID: "description", Kind: "text", Style: "description"})
	before, after := qualityBlockShape(template, "root"), qualityBlockShape(actual, "root")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("description changed body shape: %v %v", before, after)
	}
	actual[5].ChildrenIDs = nil
	if reflect.DeepEqual(before, qualityBlockShape(actual, "root")) {
		t.Fatal("lost body child went unnoticed")
	}
}

func TestStringSliceEncodedAsNativeList(t *testing.T) {
	value := toProtoValue([]string{"object-a", "object-b"})
	items := value.GetListValue().GetValues()
	if len(items) != 2 || items[0].GetStringValue() != "object-a" || items[1].GetStringValue() != "object-b" {
		t.Fatalf("Go string slice was encoded as text: %v", value)
	}
	empty := toProtoValue([]string{})
	if empty.GetListValue() == nil {
		t.Fatal("empty string slice must clear with an actual empty native list")
	}
}
