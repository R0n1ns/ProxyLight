package app

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestPprofRequiresTokenAndStaysOnAdmin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"version":1,"admin":{"pprof":true,"token_env":"PROXYLIGHT_TEST_PROFILE_TOKEN"}}`)
	t.Setenv("PROXYLIGHT_TEST_PROFILE_TOKEN", "")
	if a, err := New(path); err == nil {
		a.Close(context.Background())
		t.Fatal("profiling enabled without authentication")
	}
	t.Setenv("PROXYLIGHT_TEST_PROFILE_TOKEN", "synthetic-test-token")
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	for _, tc := range []struct {
		token string
		want  int
	}{{"", 403}, {"Bearer wrong", 403}, {"Bearer synthetic-test-token", 200}} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/debug/pprof/heap", nil)
		req.Header.Set("Authorization", tc.token)
		a.Admin().ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("pprof token status=%d want %d", w.Code, tc.want)
		}
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/debug/pprof/heap", nil))
	if w.Code != 404 {
		t.Fatal("pprof exposed on primary")
	}
	write(`{"version":1}`)
	disabled, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer disabled.Close(context.Background())
	w = httptest.NewRecorder()
	disabled.Admin().ServeHTTP(w, httptest.NewRequest("GET", "/debug/pprof/heap", nil))
	if w.Code != 404 {
		t.Fatal("pprof enabled by default")
	}
}
