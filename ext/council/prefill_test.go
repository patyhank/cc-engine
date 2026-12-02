package council

import (
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/pkg/model"
)

func TestBuildPrefill(t *testing.T) {
	items := []model.OutputItem{
		{Kind: model.OutUser, Text: "first request"},
		{Kind: model.OutAssistant, Text: "ok"},
		{Kind: model.OutTool, Tool: &model.ToolCall{Name: "Read", Summary: "auth/rotate.go"}},
		{Kind: model.OutTool, Tool: &model.ToolCall{Name: "Edit", Summary: "auth/login.go · +3 −1"}},
		{Kind: model.OutTool, Tool: &model.ToolCall{Name: "Bash", Summary: "go test ./..."}},
		{Kind: model.OutTool, Tool: &model.ToolCall{Name: "Read", Summary: "auth/rotate.go"}},
		{Kind: model.OutArtifact, Ref: "a1"},
		{Kind: model.OutUser, Text: "last request"},
	}
	pf := buildPrefill(items, "", []string{"C:/proj"}, func(id model.ID) string { return "Plan " + string(id) })
	if pf.Problem != "last request" {
		t.Fatalf("problem=%q", pf.Problem)
	}
	want := []string{"auth/login.go", "auth/rotate.go", "C:/proj"}
	if strings.Join(pf.Files, ",") != strings.Join(want, ",") {
		t.Fatalf("files=%v", pf.Files)
	}
	if !strings.Contains(pf.Context, "first request") || !strings.Contains(pf.Context, "Plan a1") {
		t.Fatalf("context=%q", pf.Context)
	}
	if got := buildPrefill(items, " picked ", nil, nil).Problem; got != "picked" {
		t.Fatalf("selection problem=%q", got)
	}
}
