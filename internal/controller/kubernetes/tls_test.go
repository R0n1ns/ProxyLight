package kubernetes

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTLSAndEndpointReadiness(t *testing.T) {
	s := fixtureState()
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	pair := server.TLS.Certificates[0]
	key, e := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if e != nil {
		t.Fatal(e)
	}
	s["secrets"]["ns/tls"] = Object{Type: "kubernetes.io/tls", Data: map[string][]byte{"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), "tls.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})}}
	s["ingresses"]["ns/api"] = object("ns", "api", `{"ingressClassName":"proxylight","tls":[{"hosts":["example.com"],"secretName":"tls"}]}`)
	_, certs, e := Translate(baseConfig(), s, "proxylight")
	if e != nil || certs["example.com"] == nil {
		t.Fatal("valid fixture TLS", e)
	}
	s["ingresses"]["ns/api"] = object("ns", "api", `{"ingressClassName":"proxylight","tls":[{"hosts":["wrong.invalid"],"secretName":"tls"}]}`)
	if _, _, e = Translate(baseConfig(), s, "proxylight"); e == nil {
		t.Fatal("hostname mismatch accepted")
	}
	s = fixtureState()
	v := s["endpointslices"]["ns/slice"]
	no := false
	v.Endpoints[0].Conditions.Ready = &no
	s["endpointslices"]["ns/slice"] = v
	c, _, e := Translate(baseConfig(), s, "proxylight")
	if e != nil {
		t.Fatal(e)
	}
	for _, u := range c.Upstreams {
		if len(u.Endpoints) != 0 {
			t.Fatal("not-ready endpoint used")
		}
	}
	v.Endpoints[0].Conditions.Ready = nil
	v.AddressType = "IPv6"
	v.Endpoints[0].Addresses = []string{"::1"}
	s["endpointslices"]["ns/slice"] = v
	c, _, e = Translate(baseConfig(), s, "proxylight")
	if e != nil {
		t.Fatal(e)
	}
	for _, u := range c.Upstreams {
		if len(u.Endpoints) != 1 || u.Endpoints[0] != "http://[::1]:8080" {
			t.Fatal("IPv6 resolution", u)
		}
	}
}
