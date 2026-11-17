package app

import (
	"context"
	"crypto/tls"
	"net/http/httptest"
	"os"
	"path/filepath"
	"proxylight/internal/config"
	"testing"
)

func TestExternalReadinessApplyAndTLS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bootstrap.json")
	os.WriteFile(path, []byte(`{"version":1}`), 0600)
	a, e := New(path)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	a.UseExternal()
	ready := func() int {
		w := httptest.NewRecorder()
		a.Admin().ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
		return w.Code
	}
	if ready() != 503 {
		t.Fatal("ready before sync")
	}
	if a.Reload() == nil {
		t.Fatal("external source allowed file reload")
	}
	c := a.Config()
	c.Upstreams = map[string]config.Upstream{"missing": {AllowEmpty: true}}
	c.Routes = []config.Route{{ID: "api", Upstream: "missing", Match: config.Match{Path: config.Predicate{Type: "prefix", Value: "/api"}}}}
	first := &tls.Certificate{Certificate: [][]byte{[]byte("first")}}
	if e = a.Apply(&c, map[string]*tls.Certificate{"*.example.test": first}); e != nil {
		t.Fatal(e)
	}
	if ready() != 200 {
		t.Fatal("not ready after sync")
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/api", nil))
	if w.Code != 503 {
		t.Fatal("empty endpoint should yield 503")
	}
	cert, e := a.GetCertificate(&tls.ClientHelloInfo{ServerName: "a.example.test"})
	if e != nil || cert != first {
		t.Fatal("wildcard certificate")
	}
	second := &tls.Certificate{Certificate: [][]byte{[]byte("second")}}
	if e = a.Apply(&c, map[string]*tls.Certificate{"a.example.test": second}); e != nil {
		t.Fatal(e)
	}
	cert, _ = a.GetCertificate(&tls.ClientHelloInfo{ServerName: "a.example.test"})
	if cert != second {
		t.Fatal("TLS rotation failed")
	}
	bad := c
	bad.Routes = []config.Route{{ID: "invalid", Upstream: "unknown"}}
	if a.Apply(&bad, nil) == nil {
		t.Fatal("invalid config applied")
	}
	cert, _ = a.GetCertificate(&tls.ClientHelloInfo{ServerName: "a.example.test"})
	if cert != second {
		t.Fatal("invalid config replaced TLS")
	}
	c.Routes = nil
	c.Upstreams = nil
	if e = a.Apply(&c, nil); e != nil {
		t.Fatal(e)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/api", nil))
	if w.Code != 404 {
		t.Fatal("deleted ingress route remains")
	}
}
