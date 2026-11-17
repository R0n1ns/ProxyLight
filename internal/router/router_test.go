package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"proxylight/internal/config"
	"testing"
)

func TestIndexedEqualsLinear(t *testing.T) {
	routes := []config.Route{{ID: "root", Match: config.Match{Path: config.Predicate{Type: "prefix", Value: "/"}}}, {ID: "prefix", Match: config.Match{Path: config.Predicate{Type: "prefix", Value: "/api"}}}, {ID: "exact", Match: config.Match{Path: config.Predicate{Type: "exact", Value: "/api/orders"}, Headers: []config.Predicate{{Name: "X-Release", Type: "exact", Value: "canary"}}}}, {ID: "regex", Priority: 2, Match: config.Match{Path: config.Predicate{Type: "regex", Value: "/api/[0-9]+"}}}}
	r, e := New(routes)
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"/", "/api", "/api/", "/api/orders", "/apix", "/api/123", "/other"} {
		for _, h := range []string{"", "canary"} {
			q := httptest.NewRequest("GET", p, nil)
			q.Header.Set("X-Release", h)
			a, b := r.Match(q), r.Linear(q)
			if a != b {
				t.Fatalf("%s %s indexed=%v linear=%v", p, h, a, b)
			}
		}
	}
}
func FuzzRouter(f *testing.F) {
	f.Add("/api/abc")
	r, _ := New([]config.Route{{ID: "api", Match: config.Match{Path: config.Predicate{Type: "prefix", Value: "/api"}}}})
	f.Fuzz(func(t *testing.T, path string) {
		q := httptest.NewRequest("GET", "http://test/", nil)
		q.URL.Path = path
		if r.Match(q) != r.Linear(q) {
			t.Fatalf("mismatch %q", path)
		}
	})
}
func BenchmarkRouter(b *testing.B) {
	for _, n := range []int{10, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			routes := make([]config.Route, n)
			for i := range routes {
				routes[i] = config.Route{ID: fmt.Sprint(i), Match: config.Match{Path: config.Predicate{Type: "exact", Value: fmt.Sprintf("/api/%d", i)}}}
			}
			r, _ := New(routes)
			q := httptest.NewRequest("GET", fmt.Sprintf("/api/%d", n-1), nil)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r.Match(q)
			}
		})
	}
}

func BenchmarkRouterMixed(b *testing.B) {
	for _, n := range []int{10, 100, 1000} {
		routes := make([]config.Route, n)
		requests := make([]*http.Request, 0, 4)
		for i := range routes {
			kind := "exact"
			if i%10 >= 6 {
				kind = "prefix"
			}
			if i%10 == 9 {
				kind = "regex"
			}
			path := fmt.Sprintf("/bench/%s/%d", kind, i)
			requestPath := path
			if kind == "prefix" {
				requestPath += "/item"
			}
			if kind == "regex" {
				path += "/[0-9]+"
				requestPath += "/123"
			}
			routes[i] = config.Route{ID: fmt.Sprintf("r%04d", i), Match: config.Match{Path: config.Predicate{Type: kind, Value: path}, Headers: []config.Predicate{{Name: "X-Bench", Type: "exact", Value: "yes"}}}}
			if i == 0 || i == n/2 || i == n-1 {
				q := httptest.NewRequest("GET", requestPath, nil)
				q.Header.Set("X-Bench", "yes")
				requests = append(requests, q)
			}
		}
		requests = append(requests, httptest.NewRequest("GET", "/missing", nil))
		r, err := New(routes)
		if err != nil {
			b.Fatal(err)
		}
		for _, mode := range []string{"indexed", "linear"} {
			b.Run(fmt.Sprintf("%s/%d", mode, n), func(b *testing.B) {
				match := r.Match
				if mode == "linear" {
					match = r.Linear
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					match(requests[i%len(requests)])
				}
			})
		}
	}
}
