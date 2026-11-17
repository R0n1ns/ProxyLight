package kubernetes

import (
	"encoding/json"
	"proxylight/internal/config"
)

const ControllerName = "proxylight.io/ingress-controller"

type Meta struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace"`
	ResourceVersion string            `json:"resourceVersion"`
	Created         string            `json:"creationTimestamp"`
	Labels          map[string]string `json:"labels"`
}
type Object struct {
	Metadata    Meta              `json:"metadata"`
	Spec        json.RawMessage   `json:"spec"`
	Data        map[string][]byte `json:"data"`
	Type        string            `json:"type"`
	AddressType string            `json:"addressType"`
	Ports       []SlicePort       `json:"ports"`
	Endpoints   []Endpoint        `json:"endpoints"`
}
type SlicePort struct {
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
}
type Endpoint struct {
	Addresses  []string `json:"addresses"`
	Conditions struct {
		Ready       *bool `json:"ready"`
		Terminating bool  `json:"terminating"`
	} `json:"conditions"`
}
type Backend struct {
	Service *struct {
		Name string `json:"name"`
		Port struct {
			Name   string `json:"name"`
			Number int    `json:"number"`
		} `json:"port"`
	} `json:"service"`
}
type Ingress struct {
	Class   string   `json:"ingressClassName"`
	Default *Backend `json:"defaultBackend"`
	Rules   []struct {
		Host string `json:"host"`
		HTTP *struct {
			Paths []struct {
				Path    string  `json:"path"`
				Type    string  `json:"pathType"`
				Backend Backend `json:"backend"`
			} `json:"paths"`
		} `json:"http"`
	} `json:"rules"`
	TLS []struct {
		Hosts  []string `json:"hosts"`
		Secret string   `json:"secretName"`
	} `json:"tls"`
}
type Service struct {
	Type  string `json:"type"`
	Ports []struct {
		Name     string `json:"name"`
		Port     int    `json:"port"`
		Protocol string `json:"protocol"`
	} `json:"ports"`
}
type Policy struct {
	Ingress string             `json:"ingressName"`
	Headers []config.Predicate `json:"headers"`
	Query   []config.Predicate `json:"query"`
	Cookies []config.Predicate `json:"cookies"`
	Mirror  *struct {
		Service string          `json:"service"`
		Port    int             `json:"port"`
		Ratio   float64         `json:"ratio"`
		Timeout config.Duration `json:"timeout"`
		MaxBody int64           `json:"maxBodyBytes"`
		Headers []string        `json:"allowedHeaders"`
		Methods []string        `json:"methods"`
	} `json:"mirror"`
}
type State map[string]map[string]Object

func key(m Meta) string { return m.Namespace + "/" + m.Name }
