package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"proxylight/internal/config"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpstreamRoundRobinHealthRecovery(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(503)
		}
	}))
	defer backend.Close()
	u := newUpstream(config.Upstream{Endpoints: []string{backend.URL, backend.URL + "/second"}, HealthPath: "/health"})
	defer u.close()
	for i := 0; i < 6; i++ {
		want := backend.URL
		if i%2 == 1 {
			want += "/second"
		}
		if got := u.pick(); got == nil || got.String() != want {
			t.Fatalf("pick %d: %v", i, got)
		}
	}
	wait := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			if (u.pick() != nil) == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("health did not become %v", want)
	}
	healthy.Store(false)
	wait(false)
	healthy.Store(true)
	wait(true)
}

func TestHTTP2UpstreamTrust(t *testing.T) {
	var protocol atomic.Int32
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protocol.Store(int32(r.ProtoMajor))
		w.Write([]byte("trusted"))
	}))
	backend.EnableHTTP2 = true
	backend.StartTLS()
	defer backend.Close()
	for _, trusted := range []bool{false, true} {
		t.Run(fmt.Sprint(trusted), func(t *testing.T) {
			u := newUpstream(config.Upstream{Endpoints: []string{backend.URL}})
			defer u.close()
			if trusted {
				roots := x509.NewCertPool()
				roots.AddCert(backend.Certificate())
				u.transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", backend.URL, nil)
			resp, err := u.transport.RoundTrip(req)
			if !trusted {
				if err == nil {
					resp.Body.Close()
					t.Fatal("untrusted TLS accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.ProtoMajor != 2 || protocol.Load() != 2 || string(body) != "trusted" {
				t.Fatalf("response %s %s", resp.Proto, body)
			}
		})
	}
}

func TestUnavailableUpstreamFallback(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("fallback")) }))
	defer backend.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	text := fmt.Sprintf(`{"version":1,"upstreams":{"empty":{"allow_empty":true,"endpoints":[],"fallback":"backup"},"backup":{"endpoints":[%q]}},"routes":[{"id":"all","upstream":"empty"}]}`, backend.URL)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest("GET", "http://test/", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "fallback" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestIncompleteAndEarlyResponseReleaseMirrorBudget(t *testing.T) {
	for _, early := range []bool{false, true} {
		t.Run(fmt.Sprint(early), func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if early {
					w.Header().Set("Connection", "close")
					w.WriteHeader(413)
					w.(http.Flusher).Flush()
					return
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					w.WriteHeader(400)
					return
				}
				w.WriteHeader(200)
			}))
			defer backend.Close()
			var copies atomic.Int32
			shadow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { copies.Add(1); io.Copy(io.Discard, r.Body) }))
			defer shadow.Close()
			path := filepath.Join(t.TempDir(), "config.json")
			text := fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]},"s":{"endpoints":[%q]}},"routes":[{"id":"all","upstream":"p","mirror":{"enabled":true,"upstream":"s","ratio":1,"methods":["POST"]}}]}`, backend.URL, shadow.URL)
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			a, err := New(path)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(context.Background())
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var source io.ReadCloser = io.NopCloser(strings.NewReader("short"))
			length := int64(100)
			if early {
				source = &slowRequestBody{ctx: ctx}
				length = -1
			}
			req := httptest.NewRequest("POST", "http://test/", source).WithContext(ctx)
			req.ContentLength = length
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); a.ServeHTTP(w, req) }()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("request hung")
			}
			if early && w.Code != 413 {
				t.Fatalf("primary response lost: %d", w.Code)
			}
			if !early && w.Code < 400 {
				t.Fatalf("incomplete body accepted: %d", w.Code)
			}
			families, err := a.Metrics.Registry.Gather()
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range families {
				if f.GetName() == "proxylight_mirror_buffer_bytes" && f.Metric[0].GetGauge().GetValue() != 0 {
					t.Fatal("capture budget leaked")
				}
			}
			if copies.Load() != 0 {
				t.Fatal("incomplete body mirrored")
			}
		})
	}
}

type slowRequestBody struct{ ctx context.Context }

func (b *slowRequestBody) Read(p []byte) (int, error) {
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	case <-time.After(20 * time.Millisecond):
		p[0] = 'x'
		return 1, nil
	}
}
func (b *slowRequestBody) Close() error { return nil }

func TestGracefulShutdownPreservesActivePrimary(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			w.Write([]byte("completed"))
		case <-r.Context().Done():
		}
	}))
	defer backend.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	text := fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]}},"routes":[{"id":"all","upstream":"p"}]}`, backend.URL)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	server := httptest.NewServer(a)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "GET", server.URL, nil)
		resp, err := server.Client().Do(req)
		if err == nil {
			body, e := io.ReadAll(resp.Body)
			resp.Body.Close()
			err = e
			if resp.StatusCode != 200 || string(body) != "completed" {
				err = fmt.Errorf("response: %d %q", resp.StatusCode, body)
			}
		}
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("primary never started")
	}
	done := make(chan error, 1)
	go func() { done <- server.Config.Shutdown(ctx) }()
	close(release)
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("request hung")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("shutdown hung")
	}
	a.Close(ctx)
}
