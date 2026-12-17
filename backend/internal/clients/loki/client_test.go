package loki

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildLogQL(t *testing.T) {
	ql := BuildLogQL("boutique", "frontend", "")
	expected := `kubernetes_namespace_name="boutique", kubernetes_pod_name=~"frontend($|[-.]).*"`
	if ql != "{"+expected+"}" {
		t.Errorf("BuildLogQL() = %q, want %q", ql, "{"+expected+"}")
	}

	qlWithFilter := BuildLogQL("boutique", "frontend", "error")
	expectedFilter := `kubernetes_namespace_name="boutique", kubernetes_pod_name=~"frontend($|[-.]).*"} |~ "(?i)error"`
	if qlWithFilter != "{"+expectedFilter {
		t.Errorf("BuildLogQL() with filter = %q, want %q", qlWithFilter, "{"+expectedFilter)
	}
}

func TestGetLogVolumeValidatesStepAndSurfacesErrors(t *testing.T) {
	c := NewClient("http://127.0.0.1:0")
	if _, err := c.GetLogVolumeWithPods(context.Background(), "boutique", "frontend", nil, 1000, 1300, "1m]))"); err == nil {
		t.Fatal("expected invalid step to fail")
	}

	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "loki down", http.StatusInternalServerError)
	}))
	defer srv500.Close()
	if _, err := NewClient(srv500.URL).GetLogVolumeWithPods(context.Background(), "boutique", "frontend", nil, 1000, 1300, "1m"); err == nil {
		t.Fatal("expected HTTP 500 from Loki to return error")
	}

	srvPartialErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if strings.Contains(q, "error|fatal") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "error",
				"error":  "query timeout",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "matrix",
				"result": []any{
					map[string]any{"values": [][]any{{1000, "5"}}},
				},
			},
		})
	}))
	defer srvPartialErr.Close()
	if _, err := NewClient(srvPartialErr.URL).GetLogVolumeWithPods(context.Background(), "boutique", "frontend", nil, 1000, 1300, "1m"); err == nil {
		t.Fatal("expected status=error on error-count query to return error")
	}
}

func TestNormalizeLogLineAndExactPodSelector(t *testing.T) {
	if got := normalizeLogLine("{\"log\":\"hello\\n\"}\n"); got != "hello" {
		t.Fatalf("trailing newline envelope = %q, want %q", got, "hello")
	}
	if got := normalizeLogLine("{\"log\":\"   \"}\n"); got != "   " {
		t.Fatalf("empty log field leaked envelope: %q", got)
	}
	ql := BuildLogQLForPods("boutique", []string{"api-abc", "api-def", "api-abc"}, "")
	if ql != `{kubernetes_namespace_name="boutique", kubernetes_pod_name=~"^(api-abc|api-def)$"}` {
		t.Fatalf("BuildLogQLForPods = %q", ql)
	}

	if got := BuildLogQLForPods("boutique", []string{"api-abc"}, "timeout"); !strings.Contains(got, `|~ "(?i)timeout"`) {
		t.Fatalf("BuildLogQLForPods default filter = %q", got)
	}
	if got := BuildLogQLForPods("boutique", []string{"api-abc"}, "(?s)panic"); !strings.Contains(got, `|~ "(?s)panic"`) {
		t.Fatalf("BuildLogQLForPods explicit inline flag = %q", got)
	}
	if got := BuildLogQLForServices("boutique", []string{"api"}, "err"); !strings.Contains(got, `|~ "(?i)err"`) {
		t.Fatalf("BuildLogQLForServices default filter = %q", got)
	}
	if got := BuildLogQLForServices("boutique", []string{"api"}, "(?-i)Err"); !strings.Contains(got, `|~ "(?-i)Err"`) {
		t.Fatalf("BuildLogQLForServices explicit inline flag = %q", got)
	}
	if got := BuildLogQL("boutique", "api", "(?-i)Err"); !strings.Contains(got, `|~ "(?-i)Err"`) {
		t.Fatalf("BuildLogQL explicit inline flag = %q", got)
	}
}
