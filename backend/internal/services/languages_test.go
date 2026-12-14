package services

import (
	"testing"

	"github.com/kubevision/backend/models"
)

func TestLanguageCatalogMajorityWins(t *testing.T) {
	cat := NewLanguageCatalog(nil, nil)

	cat.NoteLanguage("cartservice", "dotnet")
	cat.NoteLanguage("cartservice", "dotnet")
	cat.NoteLanguage("cartservice", "cpp")

	if got := cat.TraceLanguages()["cartservice"]; got != "dotnet" {
		t.Errorf("language = %q, want dotnet (stray observation must not flip)", got)
	}

	for i := 0; i < 3; i++ {
		cat.NoteLanguage("cartservice", "cpp")
	}
	if got := cat.TraceLanguages()["cartservice"]; got != "cpp" {
		t.Errorf("language = %q, want cpp (majority must win)", got)
	}
}

func TestLanguageCatalogNormalizesAndSkipsEmpty(t *testing.T) {
	cat := NewLanguageCatalog(nil, nil)
	cat.NoteLanguage(" frontend ", " Go ")
	if got := cat.TraceLanguages()["frontend"]; got != "go" {
		t.Errorf("language = %q, want go", got)
	}

	cat.NoteLanguage("", "go")
	cat.NoteLanguage("empty", "   ")
	if _, exists := cat.TraceLanguages()[""]; exists {
		t.Error("empty service name must not be recorded")
	}
	if _, exists := cat.TraceLanguages()["empty"]; exists {
		t.Error("empty language must not be recorded")
	}
}

func TestLanguageCatalogSnapshotIsACopy(t *testing.T) {
	cat := NewLanguageCatalog(nil, nil)
	cat.NoteLanguage("frontend", "go")

	snapshot := cat.TraceLanguages()
	snapshot["frontend"] = "mutated"

	if got := cat.TraceLanguages()["frontend"]; got != "go" {
		t.Errorf("callers must not be able to mutate the cache, got %q", got)
	}
}

func TestLanguageCatalogNoteSpans(t *testing.T) {
	cat := NewLanguageCatalog(nil, nil)
	cat.NoteSpans([]models.Span{
		{ServiceName: "adservice", Attributes: map[string]string{"telemetry.sdk.language": "Java"}},
		{ServiceName: "frontend", Attributes: map[string]string{}},
	})
	if got := cat.TraceLanguages()["adservice"]; got != "java" {
		t.Errorf("adservice = %q, want java", got)
	}
}

func TestMergeServiceLanguagesPrefersMetrics(t *testing.T) {
	fromMetrics := map[string]string{
		"frontend":    "go",
		"cartservice": "dotnet",
	}
	fromTraces := map[string]string{
		"frontend":     "python",
		"emailservice": " Python ",
	}

	merged := MergeServiceLanguages(fromMetrics, fromTraces)
	if got, want := merged["frontend"], "go"; got != want {
		t.Errorf("frontend = %q, want %q", got, want)
	}
	if got, want := merged["cartservice"], "dotnet"; got != want {
		t.Errorf("cartservice = %q, want %q", got, want)
	}
	if got, want := merged["emailservice"], "python"; got != want {
		t.Errorf("emailservice = %q, want %q", got, want)
	}
	if got := MergeServiceLanguages(nil, nil); got != nil {
		t.Errorf("no observations must yield nil, got %v", got)
	}
}

func TestAttachNodeLanguagesOnlyServiceNodes(t *testing.T) {
	topology := &models.Topology{Nodes: []models.Node{
		{ID: "frontend", Type: "service"},
		{ID: "redis-cart", Type: "service"},
		{ID: "external:db.example", Type: "external"},
		{ID: "other/frontend", Type: "cross-namespace"},
	}}

	AttachNodeLanguages(topology, map[string]string{
		"frontend":            "go",
		"external:db.example": "postgres",
		"other/frontend":      "go",
	})

	if got, want := topology.Nodes[0].Language, "go"; got != want {
		t.Errorf("service node language = %q, want %q", got, want)
	}
	if got := topology.Nodes[1].Language; got != "" {
		t.Errorf("unobserved service language = %q, want empty", got)
	}
	for _, index := range []int{2, 3} {
		if got := topology.Nodes[index].Language; got != "" {
			t.Errorf("node %s language = %q, want empty", topology.Nodes[index].Type, got)
		}
	}
	AttachNodeLanguages(nil, map[string]string{"frontend": "go"})
}
