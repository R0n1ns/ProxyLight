package kubernetes

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"proxylight/internal/config"
	"proxylight/internal/router"
	"sort"
	"strconv"
	"strings"
	"time"
)

func Translate(base config.Config, state State, class string) (*config.Config, map[string]*tls.Certificate, error) {
	c := base
	c.Upstreams = map[string]config.Upstream{}
	c.Routes = nil
	certs := map[string]*tls.Certificate{}
	cls, exists := state["ingressclasses"]["/"+class]
	if !exists {
		return &c, certs, nil
	}
	var spec struct {
		Controller string `json:"controller"`
	}
	if e := json.Unmarshal(cls.Spec, &spec); e != nil {
		return nil, nil, e
	}
	if spec.Controller != ControllerName {
		return &c, certs, nil
	}
	ingresses := []Object{}
	for _, o := range state["ingresses"] {
		ingresses = append(ingresses, o)
	}
	sort.Slice(ingresses, func(i, j int) bool {
		a, b := ingresses[i], ingresses[j]
		if a.Metadata.Created != b.Metadata.Created {
			return a.Metadata.Created < b.Metadata.Created
		}
		return key(a.Metadata) < key(b.Metadata)
	})
	occupied := map[string]bool{}
	defaultTaken := false
	upstream := func(ns string, b Backend) (string, error) {
		if b.Service == nil {
			return "", fmt.Errorf("unsupported resource backend")
		}
		name := b.Service.Name
		if strings.Contains(name, "/") || name == "" {
			return "", fmt.Errorf("invalid service reference")
		}
		port := b.Service.Port
		id := ns + "/" + name + "/" + port.Name + strconv.Itoa(port.Number)
		u := config.Upstream{AllowEmpty: true, Timeout: config.Duration(2 * time.Second)}
		obj, ok := state["services"][ns+"/"+name]
		if !ok {
			c.Upstreams[id] = u
			return id, nil
		}
		var svc Service
		if e := json.Unmarshal(obj.Spec, &svc); e != nil {
			return "", e
		}
		portName := ""
		found := false
		for _, p := range svc.Ports {
			if (port.Name != "" && p.Name == port.Name) || (port.Number > 0 && p.Port == port.Number) {
				if p.Protocol != "" && p.Protocol != "TCP" {
					return "", fmt.Errorf("non TCP service")
				}
				found = true
				portName = p.Name
				break
			}
		}
		if !found {
			c.Upstreams[id] = u
			return id, nil
		}
		unique := map[string]bool{}
		for _, slice := range state["endpointslices"] {
			if slice.Metadata.Namespace != ns || slice.Metadata.Labels["kubernetes.io/service-name"] != name || (slice.AddressType != "IPv4" && slice.AddressType != "IPv6") {
				continue
			}
			for _, p := range slice.Ports {
				if p.Name != portName || p.Port < 1 || p.Port > 65535 || (p.Protocol != "" && p.Protocol != "TCP") {
					continue
				}
				for _, e := range slice.Endpoints {
					if e.Conditions.Terminating || (e.Conditions.Ready != nil && !*e.Conditions.Ready) {
						continue
					}
					for _, address := range e.Addresses {
						if net.ParseIP(address) == nil {
							return "", fmt.Errorf("invalid endpoint IP")
						}
						unique["http://"+net.JoinHostPort(address, strconv.Itoa(p.Port))] = true
					}
				}
			}
		}
		for endpoint := range unique {
			u.Endpoints = append(u.Endpoints, endpoint)
		}
		sort.Strings(u.Endpoints)
		c.Upstreams[id] = u
		return id, nil
	}
	for _, obj := range ingresses {
		var ing Ingress
		if e := json.Unmarshal(obj.Spec, &ing); e != nil {
			return nil, nil, e
		}
		if ing.Class != class {
			continue
		}
		ns := obj.Metadata.Namespace
		var policy *Policy
		for _, p := range state["proxypolicies"] {
			if p.Metadata.Namespace != ns {
				continue
			}
			var v Policy
			if e := json.Unmarshal(p.Spec, &v); e != nil {
				return nil, nil, e
			}
			if v.Ingress == obj.Metadata.Name {
				if policy != nil {
					return nil, nil, fmt.Errorf("multiple policies for %s", key(obj.Metadata))
				}
				policy = &v
			}
		}
		add := func(host, path, typ string, b Backend, isDefault bool) error {
			if path == "" {
				path = "/"
			}
			if typ == "ImplementationSpecific" || typ == "" {
				typ = "Prefix"
			}
			if typ == "Prefix" {
				path = strings.TrimRight(path, "/")
				if path == "" {
					path = "/"
				}
			}
			kind := "prefix"
			if typ == "Exact" {
				kind = "exact"
			} else if typ != "Prefix" {
				return fmt.Errorf("unsupported pathType")
			}
			conflict := host + "|" + path + "|" + kind
			if occupied[conflict] && !isDefault {
				return nil
			}
			if !isDefault {
				occupied[conflict] = true
			}
			id, e := upstream(ns, b)
			if e != nil {
				return e
			}
			priority := len(path) * 2
			if kind == "exact" {
				priority++
			}
			if isDefault {
				priority = -1
			}
			r := config.Route{ID: fmt.Sprintf("%s/%04d", key(obj.Metadata), len(c.Routes)), Priority: priority, Upstream: id, Match: config.Match{Host: strings.ToLower(host), Path: config.Predicate{Type: kind, Value: path}}}
			if policy != nil {
				r.Match.Headers = policy.Headers
				r.Match.Query = policy.Query
				r.Match.Cookies = policy.Cookies
				if m := policy.Mirror; m != nil {
					var back Backend
					back.Service = &struct {
						Name string `json:"name"`
						Port struct {
							Name   string `json:"name"`
							Number int    `json:"number"`
						} `json:"port"`
					}{Name: m.Service}
					back.Service.Port.Number = m.Port
					mirrorID, e := upstream(ns, back)
					if e != nil {
						return e
					}
					r.Mirror = config.Mirror{Enabled: true, Upstream: mirrorID, Ratio: m.Ratio, Timeout: m.Timeout, MaxBody: m.MaxBody, Headers: m.Headers, Methods: m.Methods}
				}
			}
			c.Routes = append(c.Routes, r)
			return nil
		}
		for _, rule := range ing.Rules {
			if rule.HTTP == nil {
				continue
			}
			for _, p := range rule.HTTP.Paths {
				if e := add(rule.Host, p.Path, p.Type, p.Backend, false); e != nil {
					return nil, nil, e
				}
			}
		}
		if ing.Default != nil && !defaultTaken {
			if e := add("", "/", "Prefix", *ing.Default, true); e != nil {
				return nil, nil, e
			}
			defaultTaken = true
		}
		for _, t := range ing.TLS {
			secret, ok := state["secrets"][ns+"/"+t.Secret]
			if !ok || secret.Type != "kubernetes.io/tls" {
				return nil, nil, fmt.Errorf("missing TLS secret for %s", key(obj.Metadata))
			}
			pair, e := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
			if e != nil {
				return nil, nil, fmt.Errorf("invalid TLS key pair for %s", key(obj.Metadata))
			}
			leaf, e := x509.ParseCertificate(pair.Certificate[0])
			if e != nil {
				return nil, nil, e
			}
			for _, h := range t.Hosts {
				h = strings.ToLower(h)
				check := h
				if strings.HasPrefix(h, "*.") {
					check = "probe" + h[1:]
				}
				if e := leaf.VerifyHostname(check); e != nil {
					return nil, nil, fmt.Errorf("TLS certificate host mismatch")
				}
				if certs[h] == nil {
					certs[h] = &pair
				}
			}
		}
	}
	data, e := json.Marshal(&c)
	if e != nil {
		return nil, nil, e
	}
	validated, e := config.Parse(data)
	if e != nil {
		return nil, nil, e
	}
	if _, e = router.New(validated.Routes); e != nil {
		return nil, nil, e
	}
	return validated, certs, nil
}
