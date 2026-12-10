//go:build azurefunctions

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFunctionAPINormalizesRoutes(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "/", want: "/api/"},
		{path: "/api", want: "/api"},
		{path: "/api/songs", want: "/api/songs"},
		{path: "/songs", want: "/api/songs"},
		{path: "/t/abc", want: "/api/t/abc"},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			handler := functionAPI(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != test.want {
					t.Errorf("path = %q, want %q", r.URL.Path, test.want)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, test.path, nil))
			if recorder.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
			}
		})
	}
}
