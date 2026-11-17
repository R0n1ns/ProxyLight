package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalText(b []byte) error {
	v, e := time.ParseDuration(string(b))
	*d = Duration(v)
	return e
}
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if e := json.Unmarshal(b, &s); e != nil {
		return e
	}
	return d.UnmarshalText([]byte(s))
}
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Tag != "!!str" {
		return fmt.Errorf("duration must be string")
	}
	return d.UnmarshalText([]byte(n.Value))
}

type Server struct {
	RouterMode        string   `yaml:"router_mode" json:"router_mode"`
	Listen            string   `yaml:"listen" json:"listen"`
	ReadHeaderTimeout Duration `yaml:"read_header_timeout" json:"read_header_timeout"`
	IdleTimeout       Duration `yaml:"idle_timeout" json:"idle_timeout"`
	MaxHeaderBytes    int      `yaml:"max_header_bytes" json:"max_header_bytes"`
	MaxInflight       int      `yaml:"max_inflight" json:"max_inflight"`
	CertFile          string   `yaml:"cert_file" json:"cert_file"`
	KeyFile           string   `yaml:"key_file" json:"key_file"`
}
type Admin struct {
	Listen               string `yaml:"listen" json:"listen"`
	TokenEnv             string `yaml:"token_env" json:"token_env"`
	Pprof                bool   `yaml:"pprof" json:"pprof"`
	BlockProfileRate     int    `yaml:"block_profile_rate" json:"block_profile_rate"`
	MutexProfileFraction int    `yaml:"mutex_profile_fraction" json:"mutex_profile_fraction"`
}
type Runtime struct {
	Workers int   `yaml:"workers" json:"workers"`
	Queue   int   `yaml:"queue_capacity" json:"queue_capacity"`
	Budget  int64 `yaml:"memory_budget_bytes" json:"memory_budget_bytes"`
}
type Upstream struct {
	AllowEmpty bool     `yaml:"allow_empty" json:"allow_empty"`
	Endpoints  []string `yaml:"endpoints" json:"endpoints"`
	Timeout    Duration `yaml:"response_header_timeout" json:"response_header_timeout"`
	HealthPath string   `yaml:"health_path" json:"health_path"`
	Fallback   string   `yaml:"fallback" json:"fallback"`
}
type Predicate struct {
	Name  string `yaml:"name" json:"name"`
	Type  string `yaml:"type" json:"type"`
	Value string `yaml:"value" json:"value"`
}
type Match struct {
	Host    string      `yaml:"host" json:"host"`
	Methods []string    `yaml:"methods" json:"methods"`
	Path    Predicate   `yaml:"path" json:"path"`
	Headers []Predicate `yaml:"headers" json:"headers"`
	Query   []Predicate `yaml:"query" json:"query"`
	Cookies []Predicate `yaml:"cookies" json:"cookies"`
}
type Mirror struct {
	Enabled  bool     `yaml:"enabled" json:"enabled"`
	Upstream string   `yaml:"upstream" json:"upstream"`
	Ratio    float64  `yaml:"ratio" json:"ratio"`
	Timeout  Duration `yaml:"timeout" json:"timeout"`
	MaxBody  int64    `yaml:"max_body_bytes" json:"max_body_bytes"`
	Headers  []string `yaml:"allowed_headers" json:"allowed_headers"`
	Methods  []string `yaml:"methods" json:"methods"`
}
type Limit struct {
	RPS   float64 `yaml:"rps" json:"rps"`
	Burst int     `yaml:"burst" json:"burst"`
}
type Route struct {
	ID       string `yaml:"id" json:"id"`
	Priority int    `yaml:"priority" json:"priority"`
	Match    Match  `yaml:"match" json:"match"`
	Upstream string `yaml:"upstream" json:"upstream"`
	Mirror   Mirror `yaml:"mirror" json:"mirror"`
	Limit    Limit  `yaml:"rate_limit" json:"rate_limit"`
}
type Config struct {
	Version   int                 `yaml:"version" json:"version"`
	Server    Server              `yaml:"server" json:"server"`
	Admin     Admin               `yaml:"admin" json:"admin"`
	Runtime   Runtime             `yaml:"mirror_runtime" json:"mirror_runtime"`
	Upstreams map[string]Upstream `yaml:"upstreams" json:"upstreams"`
	Routes    []Route             `yaml:"routes" json:"routes"`
	Fallback  struct {
		Status int `yaml:"status" json:"status"`
	} `yaml:"fallback" json:"fallback"`
}

func Load(path string) (*Config, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	return Parse(b)
}
func Parse(b []byte) (*Config, error) {
	if len(b) > 4<<20 {
		return nil, fmt.Errorf("configuration exceeds 4 MiB")
	}
	c := &Config{}
	trim := bytes.TrimSpace(b)
	if len(trim) > 0 && trim[0] == '{' {
		if e := uniqueJSON(trim); e != nil {
			return nil, e
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		if e := d.Decode(c); e != nil {
			return nil, e
		}
		if e := d.Decode(new(any)); e != io.EOF {
			return nil, fmt.Errorf("multiple JSON values")
		}
	} else {
		d := yaml.NewDecoder(bytes.NewReader(b))
		d.KnownFields(true)
		if e := d.Decode(c); e != nil {
			return nil, e
		}
		if e := d.Decode(new(any)); e != io.EOF {
			return nil, fmt.Errorf("multiple YAML documents")
		}
	}
	if c.Server.Listen == "" {
		c.Server.Listen = ":8080"
	}
	if c.Server.RouterMode == "" {
		c.Server.RouterMode = "indexed"
	}
	if c.Server.RouterMode != "indexed" && c.Server.RouterMode != "linear" {
		return nil, fmt.Errorf("router_mode must be indexed or linear")
	}
	if c.Admin.BlockProfileRate < 0 || c.Admin.MutexProfileFraction < 0 || (!c.Admin.Pprof && (c.Admin.BlockProfileRate != 0 || c.Admin.MutexProfileFraction != 0)) {
		return nil, fmt.Errorf("profiling rates require pprof and must be nonnegative")
	}
	if c.Admin.Listen == "" {
		c.Admin.Listen = "127.0.0.1:9090"
	}
	if c.Server.ReadHeaderTimeout == 0 {
		c.Server.ReadHeaderTimeout = Duration(5 * time.Second)
	}
	if c.Server.IdleTimeout == 0 {
		c.Server.IdleTimeout = Duration(time.Minute)
	}
	if c.Server.MaxHeaderBytes == 0 {
		c.Server.MaxHeaderBytes = 32768
	}
	if c.Server.MaxInflight == 0 {
		c.Server.MaxInflight = 1024
	}
	if c.Runtime.Workers == 0 {
		c.Runtime.Workers = 16
	}
	if c.Runtime.Queue == 0 {
		c.Runtime.Queue = 256
	}
	if c.Runtime.Budget == 0 {
		c.Runtime.Budget = 32 << 20
	}
	if c.Fallback.Status == 0 {
		c.Fallback.Status = 404
	}
	if c.Version != 1 {
		return nil, fmt.Errorf("version must be 1")
	}
	if c.Server.ReadHeaderTimeout < 0 || c.Server.IdleTimeout < 0 || c.Server.MaxInflight < 1 || c.Server.MaxHeaderBytes < 1 || c.Runtime.Workers < 1 || c.Runtime.Workers > 1024 || c.Runtime.Queue < 1 || c.Runtime.Queue > 100000 || c.Runtime.Budget < 1 {
		return nil, fmt.Errorf("invalid runtime limits")
	}
	if (c.Server.CertFile == "") != (c.Server.KeyFile == "") {
		return nil, fmt.Errorf("cert_file and key_file required together")
	}
	if c.Fallback.Status < 400 || c.Fallback.Status > 599 {
		return nil, fmt.Errorf("fallback status must be 400..599")
	}
	for name, u := range c.Upstreams {
		if len(u.Endpoints) == 0 && !u.AllowEmpty {
			return nil, fmt.Errorf("upstream %s has no endpoints", name)
		}
		for _, s := range u.Endpoints {
			v, e := url.Parse(s)
			if e != nil || v.Hostname() == "" || v.User != nil || (v.Scheme != "http" && v.Scheme != "https") || v.RawQuery != "" || v.Fragment != "" {
				return nil, fmt.Errorf("invalid endpoint in %s", name)
			}
		}
		if u.Timeout < 0 {
			return nil, fmt.Errorf("negative timeout")
		}
		if u.Timeout == 0 {
			u.Timeout = Duration(2 * time.Second)
			c.Upstreams[name] = u
		}
		seen := map[string]bool{name: true}
		next := u.Fallback
		for next != "" {
			v, ok := c.Upstreams[next]
			if !ok || seen[next] {
				return nil, fmt.Errorf("invalid fallback chain for %s", name)
			}
			seen[next] = true
			next = v.Fallback
		}
	}
	ids := map[string]bool{}
	for i := range c.Routes {
		r := &c.Routes[i]
		if r.ID == "" || ids[r.ID] {
			return nil, fmt.Errorf("route id missing or duplicate")
		}
		ids[r.ID] = true
		if _, ok := c.Upstreams[r.Upstream]; !ok {
			return nil, fmt.Errorf("route %s: unknown upstream", r.ID)
		}
		if r.Limit.RPS < 0 || r.Limit.Burst < 0 || (r.Limit.RPS > 0 && r.Limit.Burst < 1) {
			return nil, fmt.Errorf("invalid rate limit")
		}
		m := &r.Mirror
		if m.Timeout == 0 {
			m.Timeout = Duration(500 * time.Millisecond)
		}
		if m.MaxBody == 0 {
			m.MaxBody = 65536
		}
		if m.Ratio < 0 || m.Ratio > 1 || m.Timeout < 0 || m.MaxBody < 0 || m.MaxBody > c.Runtime.Budget {
			return nil, fmt.Errorf("route %s: invalid mirror limits", r.ID)
		}
		if m.Enabled {
			if _, ok := c.Upstreams[m.Upstream]; !ok {
				return nil, fmt.Errorf("unknown mirror upstream")
			}
		}
	}
	return c, nil
}

// Reject duplicate JSON keys before decoding into structs (encoding/json otherwise accepts them).
func uniqueJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	var walk func() error
	walk = func() error {
		t, e := d.Token()
		if e != nil {
			return e
		}
		switch t {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return e
				}
				s := k.(string)
				if seen[s] {
					return fmt.Errorf("duplicate JSON key %s", s)
				}
				seen[s] = true
				if e = walk(); e != nil {
					return e
				}
			}
			_, e = d.Token()
			return e
		case json.Delim('['):
			for d.More() {
				if e = walk(); e != nil {
					return e
				}
			}
			_, e = d.Token()
			return e
		}
		return nil
	}
	return walk()
}
