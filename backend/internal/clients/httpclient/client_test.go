package httpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetJSONStatusAndDecode(t *testing.T) {
	type payload struct {
		Status string `json:"status"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/err":
			http.Error(w, "  upstream down  ", http.StatusBadGateway)
		case "/badjson":
			_, _ = w.Write([]byte(`{not-json`))
		}
	}))
	defer srv.Close()

	c := NewDefaultClient()
	got, err := GetJSON[payload](context.Background(), c, srv.URL+"/ok", "test query")
	if err != nil || got.Status != "ok" {
		t.Fatalf("GetJSON(/ok) = (%+v, %v), want ok", got, err)
	}

	_, err = GetJSON[payload](context.Background(), c, srv.URL+"/err", "test query")
	if err == nil || !strings.Contains(err.Error(), "HTTP 502: upstream down") {
		t.Fatalf("GetJSON(/err) error = %v, want trimmed HTTP 502", err)
	}

	if _, err := GetJSON[payload](context.Background(), c, srv.URL+"/badjson", "test query"); err == nil {
		t.Fatal("expected decode error for malformed JSON")
	}
}

func TestProbeHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := NewDefaultClient()
	if err := ProbeHealth(context.Background(), c, srv.URL+"/ready", "tempo"); err != nil {
		t.Fatalf("ProbeHealth(/ready) error = %v", err)
	}
	if err := ProbeHealth(context.Background(), c, srv.URL+"/down", "tempo"); err == nil || !strings.Contains(err.Error(), "status 503") {
		t.Fatalf("ProbeHealth(/down) error = %v, want status 503", err)
	}
}
