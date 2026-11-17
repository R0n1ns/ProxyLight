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

func TestHTTP2EmptyBodyMirrorCompletes(t *testing.T) {
	const count = 20
	received := make(chan struct{}, count)
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); w.Write([]byte("ok")) }))
	defer primary.Close()
	shadow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if len(b) != 0 {
			t.Error("empty GET acquired body")
		}
		received <- struct{}{}
		w.WriteHeader(200)
	}))
	defer shadow.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	text := fmt.Sprintf(`{"version":1,"upstreams":{"p":{"endpoints":[%q]},"s":{"endpoints":[%q]}},"routes":[{"id":"all","upstream":"p","mirror":{"enabled":true,"upstream":"s","ratio":1}}]}`, primary.URL, shadow.URL)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	server := httptest.NewUnstartedServer(a)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	for i := 0; i < count; i++ {
		resp, err := server.Client().Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 2 || resp.StatusCode != 200 {
			t.Fatalf("protocol/status: %s %d", resp.Proto, resp.StatusCode)
		}
	}
	for i := 0; i < count; i++ {
		select {
		case <-received:
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d of %d empty HTTP/2 requests mirrored", i, count)
		}
	}
	families, err := a.Metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "proxylight_mirror_buffer_bytes" && f.Metric[0].GetGauge().GetValue() != 0 {
			t.Fatal("empty HTTP/2 request leaked capture budget")
		}
	}
}
