package anytypefiles

import (
	"context"
	"testing"

	"github.com/anyproto/anytype-heart/pb"
	"github.com/anyproto/anytype-heart/pb/service"
	"github.com/anyproto/anytype-heart/pkg/lib/pb/model"
	"github.com/gogo/protobuf/proto"
	"github.com/gogo/protobuf/types"
	"google.golang.org/grpc"
)

type relationWriteProbe struct {
	service.ClientCommandsClient
	written map[string]*model.BlockContentDataviewRelation
}

func (p *relationWriteProbe) BlockDataviewViewRelationReplace(_ context.Context, r *pb.RpcBlockDataviewViewRelationReplaceRequest, _ ...grpc.CallOption) (*pb.RpcBlockDataviewViewRelationReplaceResponse, error) {
	p.written[r.RelationKey] = proto.Clone(r.Relation).(*model.BlockContentDataviewRelation)
	return &pb.RpcBlockDataviewViewRelationReplaceResponse{}, nil
}
func (p *relationWriteProbe) BlockDataviewViewRelationSort(context.Context, *pb.RpcBlockDataviewViewRelationSortRequest, ...grpc.CallOption) (*pb.RpcBlockDataviewViewRelationSortResponse, error) {
	return &pb.RpcBlockDataviewViewRelationSortResponse{}, nil
}
func TestViewColumnFalseAndOmittedWidthsArePreserved(t *testing.T) {
	probe := &relationWriteProbe{written: map[string]*model.BlockContentDataviewRelation{}}
	client := &Client{rpc: probe, timeout: DefaultTimeout, token: "test"}
	current := []RelationSpec{{Key: "name", IsVisible: true, Width: 333}, {Key: "topic", IsVisible: true, Width: 222}, {Key: "old", IsVisible: true, Width: 111}}
	wanted := []RelationSpec{{Key: "name", IsVisible: true}, {Key: "topic", IsVisible: false}}
	if err := client.replaceViewRelations(context.Background(), "object", "block", "view", current, wanted); err != nil {
		t.Fatal(err)
	}
	if probe.written["name"].Width != 333 || probe.written["topic"].Width != 222 || probe.written["topic"].IsVisible || probe.written["old"].IsVisible {
		t.Fatalf("lost explicit visibility/omitted width: %v", probe.written)
	}
}
func TestViewReadbackDetectsLossOfUnmodeledSettings(t *testing.T) {
	before := &model.BlockContentDataviewView{Id: "view", Name: "Old", WrapContent: true, AlternateRows: true, ListSize: 2, EndRelationKey: "end", Relations: []*model.BlockContentDataviewRelation{{Key: "name", IsVisible: true, Width: 333}}}
	wanted := proto.Clone(before).(*model.BlockContentDataviewView)
	wanted.Name = "New"
	actual := proto.Clone(wanted).(*model.BlockContentDataviewView)
	spec := ViewSpec{Name: "New"}
	spec.MarkSet(ViewFieldName)
	if err := verifyViewUpdate(wanted, actual, spec); err != nil {
		t.Fatal(err)
	}
	actual.WrapContent = false
	if err := verifyViewUpdate(wanted, actual, spec); err == nil {
		t.Fatal("lost omitted layout field was reported successful")
	}
	actual = proto.Clone(wanted).(*model.BlockContentDataviewView)
	actual.Relations[0].Width = 200
	if err := viewPreserved(wanted, actual); err == nil {
		t.Fatal("source change lost width without detection")
	}
}

type schemaSearchProbe struct{ service.ClientCommandsClient }

func (*schemaSearchProbe) ObjectSearch(_ context.Context, r *pb.RpcObjectSearchRequest, _ ...grpc.CallOption) (*pb.RpcObjectSearchResponse, error) {
	found := false
	for _, f := range r.Filters {
		if f.RelationKey == "resolvedLayout" {
			found = true
		}
	}
	if !found {
		return &pb.RpcObjectSearchResponse{}, nil
	}
	fields := map[string]*types.Value{"id": toProtoValue("prop-id"), "relationKey": toProtoValue("custom-internal"), "apiObjectKey": toProtoValue("custom"), "name": toProtoValue("Custom"), "relationFormat": toProtoValue(float64(model.RelationFormat_object)), "relationFormatObjectTypes": toProtoValue([]string{"type-person"}), "relationMaxCount": toProtoValue(float64(1))}
	return &pb.RpcObjectSearchResponse{Total: 1, Records: []*types.Struct{{Fields: fields}}}, nil
}
func TestQualityReadsCustomConstraintsFromActualRelationObjects(t *testing.T) {
	client := &Client{rpc: &schemaSearchProbe{}, timeout: DefaultTimeout, token: "test"}
	metadata, err := client.QualityMetadata(context.Background(), "space", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range metadata["properties"].([]any) {
		p := raw.(map[string]any)
		if p["key"] == "custom" {
			allowed := p["object_types"].([]string)
			if len(allowed) != 1 || allowed[0] != "type-person" || p["max_count"] != int32(1) {
				t.Fatalf("custom constraint lost: %v", p)
			}
			return
		}
	}
	t.Fatal("custom property was not read")
}

func TestColumnPatchRetainsNativeDateAndFormulaSettings(t *testing.T) {
	probe := &relationWriteProbe{written: map[string]*model.BlockContentDataviewRelation{}}
	client := &Client{rpc: probe, timeout: DefaultTimeout, token: "test"}
	raw := &model.BlockContentDataviewView{Relations: []*model.BlockContentDataviewRelation{{Key: "date", IsVisible: true, Width: 240, DateIncludeTime: true, TimeFormat: 1, DateFormat: 2, Formula: 1, Align: 1}, {Key: "zero", Width: 0, DateIncludeTime: true}}}
	current := viewFromModel(raw).Relations
	if err := client.replaceViewRelations(context.Background(), "o", "b", "v", current, []RelationSpec{{Key: "date", IsVisible: false}}); err != nil {
		t.Fatal(err)
	}
	want := proto.Clone(raw.Relations[0]).(*model.BlockContentDataviewRelation)
	want.IsVisible = false
	if !proto.Equal(want, probe.written["date"]) {
		t.Fatalf("lost native column fields: %v", probe.written["date"])
	}
	if err := client.replaceViewRelations(context.Background(), "o", "b", "v", []RelationSpec{{Key: "zero", Width: 200}}, current[1:]); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(raw.Relations[1], probe.written["zero"]) {
		t.Fatalf("native zero width replaced: %v", probe.written["zero"])
	}
}
