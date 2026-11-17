package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func streamingProxy(t *testing.T, handler http.HandlerFunc) (*httptest.Server, func()) {
	t.Helper()
	backend := httptest.NewServer(handler)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]}},"routes":[{"id":"p","upstream":"p"}]}`, backend.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(path)
	if err != nil {
		backend.Close()
		t.Fatal(err)
	}
	proxy := httptest.NewServer(a)
	return proxy, func() { proxy.Close(); a.Close(context.Background()); backend.Close() }
}

func TestStreamingFlushAndResponseTrailer(t *testing.T) {
	release := make(chan struct{})
	proxy, cleanup := streamingProxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Trailer", "X-Result")
		w.Write([]byte("first"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Write([]byte("last"))
		w.Header().Set("X-Result", "complete")
	})
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", proxy.URL, nil)
	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	if string(first) != "first" {
		t.Fatalf("first chunk: %q", first)
	}
	close(release)
	last, err := io.ReadAll(resp.Body)
	if err != nil || string(last) != "last" || resp.Trailer.Get("X-Result") != "complete" {
		t.Fatalf("body=%q trailer=%q err=%v", last, resp.Trailer.Get("X-Result"), err)
	}
}

func TestClientCancellationReachesUpstream(t *testing.T) {
	cancelled := make(chan struct{})
	proxy, cleanup := streamingProxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("first"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(cancelled)
	})
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", proxy.URL, nil)
	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	resp.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream did not observe cancellation")
	}
}
