package kubernetes

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Client struct {
	URL, TokenFile string
	HTTP           *http.Client
}

func NewClient(api, token, ca string) (*Client, error) {
	if api == "" {
		host := os.Getenv("KUBERNETES_SERVICE_HOST")
		port := os.Getenv("KUBERNETES_SERVICE_PORT")
		if host == "" {
			return nil, fmt.Errorf("kube-api or in-cluster environment required")
		}
		if port == "" {
			port = "443"
		}
		api = "https://" + net.JoinHostPort(host, port)
		if token == "" {
			token = "/var/run/secrets/kubernetes.io/serviceaccount/token"
		}
		if ca == "" {
			ca = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
		}
	}
	u, e := url.Parse(api)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("kube-api must be HTTPS URL")
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.ResponseHeaderTimeout = 10 * time.Second
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		b, e := os.ReadFile(ca)
		if e != nil {
			return nil, e
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(b) {
			return nil, fmt.Errorf("invalid kube CA")
		}
		t.TLSClientConfig.RootCAs = roots
	}
	return &Client{URL: strings.TrimRight(api, "/"), TokenFile: token, HTTP: &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *Client) get(ctx context.Context, path string, q url.Values) (*http.Response, error) {
	r, e := http.NewRequestWithContext(ctx, "GET", c.URL+path+"?"+q.Encode(), nil)
	if e != nil {
		return nil, e
	}
	if c.TokenFile != "" {
		b, e := os.ReadFile(c.TokenFile)
		if e != nil {
			return nil, e
		}
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
	}
	r.Header.Set("Accept", "application/json")
	resp, e := c.HTTP.Do(r)
	if e != nil {
		return nil, e
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("Kubernetes HTTP %d", resp.StatusCode)
	}
	return resp, nil
}
func (c *Client) List(ctx context.Context, path string) (map[string]Object, string, error) {
	objects := map[string]Object{}
	q := url.Values{"limit": {"500"}}
	rv := ""
	for {
		var page struct {
			Metadata struct {
				Version  string `json:"resourceVersion"`
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []Object `json:"items"`
		}
		requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		resp, e := c.get(requestCtx, path, q)
		if e != nil {
			cancel()
			return nil, "", e
		}
		e = json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&page)
		resp.Body.Close()
		cancel()
		if e != nil {
			return nil, "", e
		}
		for _, o := range page.Items {
			objects[key(o.Metadata)] = o
		}
		if len(objects) > 50000 {
			return nil, "", fmt.Errorf("Kubernetes collection limit exceeded")
		}
		if rv != "" && rv != page.Metadata.Version {
			return nil, "", fmt.Errorf("inconsistent list resourceVersion")
		}
		rv = page.Metadata.Version
		if page.Metadata.Continue == "" {
			return objects, rv, nil
		}
		q.Set("continue", page.Metadata.Continue)
	}
}
func (c *Client) Watch(ctx context.Context, path, rv string, update func(string, Object) error) error {
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	resp, e := c.get(ctx, path, url.Values{"watch": {"true"}, "resourceVersion": {rv}, "timeoutSeconds": {"60"}, "allowWatchBookmarks": {"true"}})
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 65536), 4<<20)
	for scanner.Scan() {
		var event struct {
			Type   string          `json:"type"`
			Object json.RawMessage `json:"object"`
		}
		if e = json.Unmarshal(scanner.Bytes(), &event); e != nil {
			return e
		}
		switch event.Type {
		case "BOOKMARK":
			continue
		case "ERROR":
			return fmt.Errorf("Kubernetes watch error: relist required")
		case "ADDED", "MODIFIED", "DELETED":
			var o Object
			if len(event.Object) > 4<<20 {
				return fmt.Errorf("watch object too large")
			}
			if e = json.Unmarshal(event.Object, &o); e != nil {
				return e
			}
			if e = update(event.Type, o); e != nil {
				return e
			}
		default:
			return fmt.Errorf("unknown watch event")
		}
	}
	if e := scanner.Err(); e != nil {
		return e
	}
	return io.EOF
}
