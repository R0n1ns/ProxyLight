package router

import (
	"fmt"
	"net"
	"net/http"
	"proxylight/internal/config"
	"regexp"
	"sort"
	"strings"
)

type test struct {
	p  config.Predicate
	re *regexp.Regexp
}

func compile(p config.Predicate) (test, error) {
	t := test{p: p}
	switch p.Type {
	case "exact", "prefix", "present":
	case "regex":
		if len(p.Value) > 2048 {
			return t, fmt.Errorf("regex too long")
		}
		r, e := regexp.Compile("^(?:" + p.Value + ")$")
		if e != nil {
			return t, e
		}
		t.re = r
	default:
		return t, fmt.Errorf("unknown predicate type %q", p.Type)
	}
	return t, nil
}
func (t test) match(v string) bool {
	switch t.p.Type {
	case "present":
		return true
	case "exact":
		return v == t.p.Value
	case "prefix":
		return strings.HasPrefix(v, t.p.Value)
	case "regex":
		return t.re.MatchString(v)
	}
	return false
}

type Rule struct {
	Config                  config.Route
	path                    test
	headers, query, cookies []test
	rank                    int
}
type node struct {
	children map[string]*node
	rules    []*Rule
}
type Router struct {
	rules []*Rule
	exact map[string][]*Rule
	root  node
	regex []*Rule
}

func New(routes []config.Route) (*Router, error) {
	r := &Router{exact: map[string][]*Rule{}, root: node{children: map[string]*node{}}}
	if len(routes) > 10000 {
		return nil, fmt.Errorf("too many routes")
	}
	for _, c := range routes {
		if c.Match.Path.Type == "" {
			c.Match.Path = config.Predicate{Type: "prefix", Value: "/"}
		}
		p, e := compile(c.Match.Path)
		if e != nil {
			return nil, e
		}
		if p.p.Type == "present" {
			return nil, fmt.Errorf("path present unsupported")
		}
		if p.p.Type != "regex" && !strings.HasPrefix(p.p.Value, "/") {
			return nil, fmt.Errorf("path must start with /")
		}
		v := &Rule{Config: c, path: p}
		for _, pair := range []struct {
			src []config.Predicate
			dst *[]test
		}{{c.Match.Headers, &v.headers}, {c.Match.Query, &v.query}, {c.Match.Cookies, &v.cookies}} {
			for _, p := range pair.src {
				if p.Name == "" {
					return nil, fmt.Errorf("predicate name required")
				}
				t, e := compile(p)
				if e != nil {
					return nil, e
				}
				*pair.dst = append(*pair.dst, t)
			}
		}
		r.rules = append(r.rules, v)
	}
	weight := func(s string) int {
		switch s {
		case "exact":
			return 0
		case "prefix":
			return 1
		}
		return 2
	}
	sort.Slice(r.rules, func(i, j int) bool {
		a, b := r.rules[i].Config, r.rules[j].Config
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		x, y := weight(a.Match.Path.Type), weight(b.Match.Path.Type)
		if x != y {
			return x < y
		}
		if x == 1 && len(a.Match.Path.Value) != len(b.Match.Path.Value) {
			return len(a.Match.Path.Value) > len(b.Match.Path.Value)
		}
		return a.ID < b.ID
	})
	for i, v := range r.rules {
		v.rank = i
		switch v.Config.Match.Path.Type {
		case "exact":
			r.exact[v.path.p.Value] = append(r.exact[v.path.p.Value], v)
		case "regex":
			r.regex = append(r.regex, v)
		case "prefix":
			n := &r.root
			for _, s := range segments(v.path.p.Value) {
				if n.children[s] == nil {
					n.children[s] = &node{children: map[string]*node{}}
				}
				n = n.children[s]
			}
			n.rules = append(n.rules, v)
		}
	}
	return r, nil
}
func segments(p string) []string {
	if p == "/" {
		return nil
	}
	return strings.Split(strings.TrimPrefix(strings.TrimSuffix(p, "/"), "/"), "/")
}
func host(s string) string {
	if h, _, e := net.SplitHostPort(s); e == nil {
		s = h
	}
	return strings.ToLower(s)
}
func hostMatches(pattern, value string) bool {
	pattern, value = host(pattern), host(value)
	if strings.HasPrefix(pattern, "*.") {
		return strings.HasSuffix(value, pattern[1:]) && strings.Count(value, ".") == strings.Count(pattern, ".")
	}
	return pattern == value
}
func (v *Rule) matches(q *http.Request) bool {
	c := v.Config.Match
	if c.Host != "" && !hostMatches(c.Host, q.Host) {
		return false
	}
	if len(c.Methods) > 0 {
		ok := false
		for _, m := range c.Methods {
			ok = ok || m == q.Method
		}
		if !ok {
			return false
		}
	}
	for _, t := range v.headers {
		values := q.Header.Values(t.p.Name)
		ok := false
		for _, s := range values {
			ok = ok || t.match(s)
		}
		if !ok {
			return false
		}
	}
	if len(v.query) > 0 {
		values := q.URL.Query()
		for _, t := range v.query {
			ok := false
			for _, s := range values[t.p.Name] {
				ok = ok || t.match(s)
			}
			if !ok {
				return false
			}
		}
	}
	if len(v.cookies) > 0 {
		cs := q.Cookies()
		for _, t := range v.cookies {
			n := 0
			ok := false
			for _, c := range cs {
				if c.Name == t.p.Name {
					n++
					ok = t.match(c.Value)
				}
			}
			if n != 1 || !ok {
				return false
			}
		}
	}
	return true
}
func (r *Router) Match(q *http.Request) *Rule {
	var best *Rule
	check := func(v *Rule) {
		if (best == nil || v.rank < best.rank) && v.matches(q) {
			best = v
		}
	}
	for _, v := range r.exact[q.URL.Path] {
		check(v)
	}
	n := &r.root
	for _, v := range n.rules {
		check(v)
	}
	for _, s := range segments(q.URL.Path) {
		n = n.children[s]
		if n == nil {
			break
		}
		for _, v := range n.rules {
			check(v)
		}
	}
	for _, v := range r.regex {
		if v.path.match(q.URL.Path) {
			check(v)
		}
	}
	return best
}
func (r *Router) Linear(q *http.Request) *Rule {
	for _, v := range r.rules {
		p := v.path.p
		ok := v.path.match(q.URL.Path)
		if p.Type == "prefix" {
			prefix := strings.TrimSuffix(p.Value, "/")
			ok = p.Value == "/" || q.URL.Path == prefix || strings.HasPrefix(q.URL.Path, prefix+"/")
		}
		if ok && v.matches(q) {
			return v
		}
	}
	return nil
}
