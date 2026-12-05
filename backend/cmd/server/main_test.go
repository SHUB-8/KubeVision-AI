package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestNoRouteServesSPAButNotAPI(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, "index.html"), []byte("<!doctype html>spa"), 0o644); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.NoRoute(noRouteHandler(dist))

	for _, tc := range []struct {
		path        string
		wantStatus  int
		wantInBody  string
		wantJSONErr bool
	}{
		{path: "/services", wantStatus: http.StatusOK, wantInBody: "spa"},
		{path: "/api", wantStatus: http.StatusNotFound, wantJSONErr: true},
		{path: "/api/v1/typo", wantStatus: http.StatusNotFound, wantJSONErr: true},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d", tc.path, rec.Code, tc.wantStatus)
		}
		if tc.wantInBody != "" && !strings.Contains(rec.Body.String(), tc.wantInBody) {
			t.Errorf("%s: body %q does not contain %q", tc.path, rec.Body.String(), tc.wantInBody)
		}
		if tc.wantJSONErr && !strings.Contains(rec.Body.String(), `"error"`) {
			t.Errorf("%s: body %q is not a JSON error", tc.path, rec.Body.String())
		}
	}
}
