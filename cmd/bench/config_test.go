package main

import (
	"encoding/json"
	"net/http/httptest"
	"proxylight/internal/config"
	"proxylight/internal/router"
	"testing"
)

func TestGeneratedWorkloadMatchesBothRouters(t *testing.T) {
	s := standard("test", "test", "h2", 100, .1)
	for _, n := range []int{10, 100, 1000} {
		s.Routes = n
		c := configuration(s)
		b, _ := json.Marshal(c)
		parsed, err := config.Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		r, err := router.New(parsed.Routes)
		if err != nil {
			t.Fatal(err)
		}
		for _, route := range parsed.Routes {
			path := route.Match.Path.Value
			if route.Match.Path.Type == "prefix" {
				path += "/item"
			}
			if route.Match.Path.Type == "regex" {
				path = path[:len(path)-len("[0-9]+")] + "123"
			}
			q := httptest.NewRequest("GET", "http://bench.test"+path+"?v=1", nil)
			q.Header.Set("X-Bench", "yes")
			q.Header.Set("Cookie", "bench=canary")
			a, b := r.Match(q), r.Linear(q)
			if a == nil || a != b || a.Config.ID != route.ID {
				t.Fatalf("workload route %s mismatch", route.ID)
			}
		}
	}
}
func TestProfilingAndMatcherValidation(t *testing.T) {
	for _, text := range []string{`{"version":1,"server":{"router_mode":"other"}}`, `{"version":1,"admin":{"block_profile_rate":1}}`, `{"version":1,"admin":{"pprof":true,"mutex_profile_fraction":-1}}`} {
		if _, err := config.Parse([]byte(text)); err == nil {
			t.Fatalf("invalid config accepted: %s", text)
		}
	}
	c, err := config.Parse([]byte(`{"version":1}`))
	if err != nil || c.Server.RouterMode != "indexed" || c.Admin.Pprof {
		t.Fatal("backward-compatible defaults")
	}
}
