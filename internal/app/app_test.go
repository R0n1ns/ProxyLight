package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConcurrentReloadAndHTTP2(t *testing.T) {
	primary := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	primary.EnableHTTP2 = true
	primary.StartTLS()
	defer primary.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(path, []byte(fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]}},"routes":[{"id":"p","upstream":"p"}]}`, primary.URL)), 0600)
	a, e := New(path)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	// Trust only this fixture certificate, leaving production verification enabled.
	a.current.upstreams["p"].transport.TLSClientConfig = primary.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	server := httptest.NewUnstartedServer(a)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	resp, e := server.Client().Get(server.URL)
	if e != nil {
		t.Fatal(e)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != 200 {
		t.Fatalf("HTTP2 %s status %d", resp.Proto, resp.StatusCode)
	}
	// Use HTTP for repeated reloads, which deliberately create fresh verified transports.
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer p.Close()
	os.WriteFile(path, []byte(fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]}},"routes":[{"id":"p","upstream":"p"}]}`, p.URL)), 0600)
	if e = a.Reload(); e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				w := httptest.NewRecorder()
				a.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
				if w.Code != 200 {
					t.Errorf("status %d", w.Code)
				}
			}
		}()
	}
	for i := 0; i < 10; i++ {
		if e = a.Reload(); e != nil {
			t.Fatal(e)
		}
	}
	wg.Wait()
}

func TestRateLimitAndAdmin(t *testing.T) {
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer p.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(path, []byte(fmt.Sprintf(`{"version":1,"admin":{"token_env":"TEST_PROXYLIGHT_TOKEN"},"upstreams":{"p":{"endpoints":[%q]}},"routes":[{"id":"p","upstream":"p","rate_limit":{"rps":0.001,"burst":1}}]}`, p.URL)), 0600)
	t.Setenv("TEST_PROXYLIGHT_TOKEN", "test-token")
	a, e := New(path)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	for i, want := range []int{204, 429} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != want {
			t.Fatalf("request %d got %d", i, w.Code)
		}
	}
	for _, auth := range []string{"", "Bearer test-token"} {
		r := httptest.NewRequest("POST", "/reload", nil)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		a.Admin().ServeHTTP(w, r)
		want := 403
		if auth != "" {
			want = 204
		}
		if w.Code != want {
			t.Fatal(w.Code)
		}
	}
}

func TestProxyMirrorReload(t *testing.T) {
	received := make(chan string, 4)
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Primary", "yes")
		w.Write(b)
	}))
	defer primary.Close()
	shadow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "" {
			t.Error("credential leaked")
		}
		received <- string(b)
		w.WriteHeader(204)
	}))
	defer shadow.Close()
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := fmt.Sprintf(`version: 1
upstreams:
  p:
    endpoints: ['%s']
  s:
    endpoints: ['%s']
routes:
  - id: api
    upstream: p
    match:
      path: {type: prefix, value: /api}
    mirror:
      enabled: true
      upstream: s
      ratio: 1
      methods: [POST]
      allowed_headers: [Authorization, Content-Type]
`, primary.URL, shadow.URL)
	os.WriteFile(path, []byte(body), 0600)
	a, e := New(path)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	server := httptest.NewServer(a)
	defer server.Close()
	for _, payload := range []string{"hello", ""} {
		r, _ := http.NewRequest("POST", server.URL+"/api/orders", strings.NewReader(payload))
		r.Header.Set("Authorization", "secret")
		resp, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != payload || resp.StatusCode != 200 || resp.Header.Get("X-Primary") != "yes" {
			t.Fatalf("primary changed %d %s", resp.StatusCode, b)
		}
		select {
		case got := <-received:
			if got != payload {
				t.Fatal(got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("mirror not received")
		}
	}
	os.WriteFile(path, []byte("version: 99"), 0600)
	if a.Reload() == nil {
		t.Fatal("invalid reload accepted")
	}
	os.WriteFile(path, []byte(strings.ReplaceAll(body, "value: /api", "value: /new")), 0600)
	if e := a.Reload(); e != nil {
		t.Fatal(e)
	}
	resp, _ := http.Get(server.URL + "/api")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatal("reload not applied")
	}
}
func TestShadowFailureDoesNotChangePrimary(t *testing.T) {
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("primary")) }))
	defer p.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(path, []byte(fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]},"s":{"endpoints":["http://127.0.0.1:1"]}},"routes":[{"id":"p","upstream":"p","mirror":{"enabled":true,"upstream":"s","ratio":1}}]}`, p.URL)), 0600)
	a, e := New(path)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	for i := 0; i < 20; i++ {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 200 || w.Body.String() != "primary" {
			t.Fatal("shadow affected primary")
		}
	}
}

func TestSlowShadowDoesNotBlockResponse(t *testing.T) {
	started := make(chan struct{}, 1)
	unblock := make(chan struct{})
	shadow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer shadow.Close()
	defer close(unblock)
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("primary")) }))
	defer primary.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]},"s":{"endpoints":[%q]}},"routes":[{"id":"p","upstream":"p","mirror":{"enabled":true,"upstream":"s","ratio":1,"timeout":"200ms"}}]}`, primary.URL, shadow.URL)), 0600)
	a, e := New(path)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { w := httptest.NewRecorder(); a.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)); done <- w }()
	select {
	case w := <-done:
		if w.Body.String() != "primary" {
			t.Fatal(w.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("primary blocked")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("shadow never started")
	}
}
