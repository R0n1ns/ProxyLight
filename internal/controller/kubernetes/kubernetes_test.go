package kubernetes

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"github.com/prometheus/client_golang/prometheus"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"proxylight/internal/config"
	"proxylight/internal/router"
	"sync/atomic"
	"testing"
	"time"
)

func object(ns, name, spec string) Object {
	return Object{Metadata: Meta{Name: name, Namespace: ns}, Spec: json.RawMessage(spec)}
}
func fixtureState() State {
	s := State{}
	for n := range resources {
		s[n] = map[string]Object{}
	}
	s["ingressclasses"]["/proxylight"] = object("", "proxylight", `{"controller":"proxylight.io/ingress-controller"}`)
	s["ingresses"]["ns/api"] = object("ns", "api", `{"ingressClassName":"proxylight","rules":[{"host":"*.example.test","http":{"paths":[{"path":"/api","pathType":"Prefix","backend":{"service":{"name":"api","port":{"name":"web"}}}},{"path":"/api/orders","pathType":"Exact","backend":{"service":{"name":"api","port":{"number":80}}}}]}}]}`)
	s["services"]["ns/api"] = object("ns", "api", `{"ports":[{"name":"web","port":80,"protocol":"TCP"}]}`)
	e := Object{Metadata: Meta{Name: "slice", Namespace: "ns", Labels: map[string]string{"kubernetes.io/service-name": "api"}}, AddressType: "IPv4", Ports: []SlicePort{{Name: "web", Port: 8080}}, Endpoints: []Endpoint{{Addresses: []string{"127.0.0.1"}}}}
	s["endpointslices"]["ns/slice"] = e
	return s
}
func baseConfig() config.Config { c, _ := config.Parse([]byte(`{"version":1}`)); return *c }
func TestTranslate(t *testing.T) {
	s := fixtureState()
	c, _, e := Translate(baseConfig(), s, "proxylight")
	if e != nil {
		t.Fatal(e)
	}
	r, _ := router.New(c.Routes)
	for _, tc := range []struct {
		host, path string
		found      bool
	}{{"a.example.test", "/api/x", true}, {"a.b.example.test", "/api", false}, {"a.example.test", "/apix", false}} {
		q := httptest.NewRequest("GET", "http://"+tc.host+tc.path, nil)
		if (r.Match(q) != nil) != tc.found {
			t.Fatal(tc)
		}
	}
	if c.Upstreams["ns/api/web0"].Endpoints[0] != "http://127.0.0.1:8080" {
		t.Fatal(c.Upstreams)
	}
	delete(s["endpointslices"], "ns/slice")
	c, _, e = Translate(baseConfig(), s, "proxylight")
	if e != nil {
		t.Fatal(e)
	}
	for _, u := range c.Upstreams {
		if len(u.Endpoints) != 0 || !u.AllowEmpty {
			t.Fatal("unavailable service must remain empty")
		}
	}
	delete(s["ingresses"], "ns/api")
	c, _, e = Translate(baseConfig(), s, "proxylight")
	if e != nil || len(c.Routes) != 0 {
		t.Fatal("ingress deletion")
	}
}
func TestPoliciesAndTLSReject(t *testing.T) {
	s := fixtureState()
	s["proxypolicies"]["ns/p"] = object("ns", "p", `{"ingressName":"api","headers":[{"name":"X-Test","type":"exact","value":"yes"}],"mirror":{"service":"api","port":80,"ratio":1}}`)
	c, _, e := Translate(baseConfig(), s, "proxylight")
	if e != nil || !c.Routes[0].Mirror.Enabled {
		t.Fatal(e)
	}
	s["proxypolicies"]["ns/q"] = s["proxypolicies"]["ns/p"]
	if _, _, e = Translate(baseConfig(), s, "proxylight"); e == nil {
		t.Fatal("duplicate policy accepted")
	}
	delete(s["proxypolicies"], "ns/q")
	s["ingresses"]["ns/api"] = object("ns", "api", `{"ingressClassName":"proxylight","tls":[{"hosts":["example.test"],"secretName":"missing"}]}`)
	if _, _, e = Translate(baseConfig(), s, "proxylight"); e == nil {
		t.Fatal("missing TLS accepted")
	}
}
func TestClientPaginationWatchAndToken(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte("first"), 0600)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("watch") == "true" {
			if r.Header.Get("Authorization") != "Bearer second" {
				t.Error("token not reloaded")
			}
			io.WriteString(w, "{\"type\":\"DELETED\",\"object\":{\"metadata\":{\"name\":\"api\",\"namespace\":\"ns\"}}}\n{\"type\":\"ERROR\",\"object\":{\"code\":410}}\n")
			return
		}
		if r.Header.Get("Authorization") != "Bearer first" {
			t.Error("token")
		}
		if r.URL.Query().Get("continue") == "" {
			io.WriteString(w, `{"metadata":{"resourceVersion":"10","continue":"next"},"items":[]}`)
		} else {
			io.WriteString(w, `{"metadata":{"resourceVersion":"10"},"items":[{"metadata":{"name":"api","namespace":"ns"}}]}`)
		}
	}))
	defer server.Close()
	c := Client{URL: server.URL, TokenFile: token, HTTP: server.Client()}
	objects, rv, e := c.List(context.Background(), "/items")
	if e != nil || rv != "10" || len(objects) != 1 {
		t.Fatal(objects, rv, e)
	}
	os.WriteFile(token, []byte("second"), 0600)
	deleted := false
	e = c.Watch(context.Background(), "/items", rv, func(typ string, o Object) error { deleted = typ == "DELETED"; return nil })
	if e == nil || !deleted || calls.Load() != 3 {
		t.Fatal("watch ERROR/delete handling", e)
	}
}
func TestControllerReconcileAndReconnect(t *testing.T) {
	s := fixtureState()
	var lists atomic.Int32
	var fail atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(503)
			return
		}
		name := ""
		for n, p := range resources {
			if p == r.URL.Path {
				name = n
			}
		}
		if r.URL.Query().Get("watch") == "true" {
			io.WriteString(w, "{\"type\":\"ERROR\",\"object\":{\"code\":410}}\n")
			return
		}
		lists.Add(1)
		items := []Object{}
		for _, o := range s[name] {
			items = append(items, o)
		}
		json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"resourceVersion": "1"}, "items": items})
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var applied atomic.Int32
	controller := New(&Client{URL: server.URL, HTTP: server.Client()}, baseConfig(), "proxylight", func(c *config.Config, _ map[string]*tls.Certificate) error {
		if len(c.Routes) != 2 {
			t.Error("partial initial sync")
		}
		applied.Add(1)
		return nil
	}, prometheus.NewRegistry())
	done := make(chan struct{})
	go func() { controller.Run(ctx); close(done) }()
	deadline := time.After(5 * time.Second)
	for applied.Load() == 0 || lists.Load() < 12 {
		select {
		case <-deadline:
			t.Fatal("reconnect not observed")
		case <-time.After(20 * time.Millisecond):
		}
	}
	fail.Store(true)
	time.Sleep(300 * time.Millisecond)
	if applied.Load() != 1 {
		t.Fatal("identical config reapplied")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("controller leaked")
	}
}
func TestNewClientRejectsInsecureAPI(t *testing.T) {
	if _, e := NewClient("http://localhost:8001", "", ""); e == nil {
		t.Fatal("insecure API accepted")
	}
}

func TestWatchDeletionPublishesNewSnapshot(t *testing.T) {
	s := fixtureState()
	remove := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := ""
		for n, p := range resources {
			if p == r.URL.Path {
				name = n
			}
		}
		if r.URL.Query().Get("watch") == "true" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			http.NewResponseController(w).Flush()
			if name == "ingresses" {
				select {
				case <-remove:
					json.NewEncoder(w).Encode(map[string]any{"type": "DELETED", "object": s["ingresses"]["ns/api"]})
					http.NewResponseController(w).Flush()
				case <-r.Context().Done():
					return
				}
			}
			<-r.Context().Done()
			return
		}
		items := []Object{}
		for _, o := range s[name] {
			items = append(items, o)
		}
		json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"resourceVersion": "1"}, "items": items})
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	published := make(chan int, 4)
	controller := New(&Client{URL: server.URL, HTTP: server.Client()}, baseConfig(), "proxylight", func(c *config.Config, _ map[string]*tls.Certificate) error { published <- len(c.Routes); return nil }, prometheus.NewRegistry())
	done := make(chan struct{})
	go func() { controller.Run(ctx); close(done) }()
	select {
	case n := <-published:
		if n != 2 {
			t.Fatal(n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("initial sync missing")
	}
	close(remove)
	select {
	case n := <-published:
		if n != 0 {
			t.Fatal("deleted ingress retained", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch deletion not applied")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watch cancel leaked")
	}
}
