package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type cluster struct {
	h                                  *harness
	kubeconfig, kind, pod, admin, base string
}

func (c *cluster) k(args ...string) string {
	c.h.t.Helper()
	return c.h.must(2*time.Minute, "kubectl", append([]string{"--kubeconfig", c.kubeconfig, "--request-timeout=90s"}, args...)...)
}
func (c *cluster) apply(name string, v any) {
	c.h.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		c.h.t.Fatal(err)
	}
	file := filepath.Join(c.h.work, name+".json")
	c.h.write(file, b)
	c.k("apply", "-f", file)
}
func (c *cluster) patch(resource, name string, patch any) {
	c.h.t.Helper()
	b, err := json.Marshal(patch)
	if err != nil {
		c.h.t.Fatal(err)
	}
	file := filepath.Join(c.h.work, "patch.json")
	c.h.write(file, b)
	c.k("-n", "proxylight", "patch", resource, name, "--type=strategic", "--patch-file", file)
}
func (c *cluster) route(path string, status int, contains string) error {
	code, b, err := request(httpClient, "GET", c.base+path, "", map[string]string{"Host": "demo.example.test"})
	if err != nil {
		return err
	}
	if code != status || !bytes.Contains(b, []byte(contains)) {
		return fmt.Errorf("route %s: status=%d body=%.250s", path, code, b)
	}
	return nil
}
func (c *cluster) waitRoute(label, path string, status int, contains string) {
	c.h.eventually(label, 45*time.Second, func() error { return c.route(path, status, contains) })
}
func policy(ratio float64, headers []any) map[string]any {
	spec := map[string]any{"ingressName": "demo", "mirror": map[string]any{"service": "shadow", "port": 80, "ratio": ratio}}
	if headers != nil {
		spec["headers"] = headers
	}
	return map[string]any{"apiVersion": "proxylight.io/v1alpha1", "kind": "ProxyPolicy", "metadata": map[string]any{"name": "demo-shadow", "namespace": "proxylight"}, "spec": spec}
}
func ingress(class, path string) map[string]any {
	return map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": map[string]any{"name": "demo", "namespace": "proxylight"}, "spec": map[string]any{"ingressClassName": class, "rules": []any{map[string]any{"host": "demo.example.test", "http": map[string]any{"paths": []any{map[string]any{"path": path, "pathType": "Prefix", "backend": map[string]any{"service": map[string]any{"name": "primary", "port": map[string]any{"name": "web"}}}}}}}}}}
}

func TestKind(t *testing.T) {
	h := newHarness(t)
	h.must(4*time.Minute, "go", "run", "./cmd/e2e-tools")
	kind := filepath.Join(h.root, ".cache", "tools", "kind")
	if runtime.GOOS == "windows" {
		kind += ".exe"
	}
	c := &cluster{h: h, kind: kind, kubeconfig: filepath.Join(h.work, "kubeconfig")}
	nodeImage := os.Getenv("PROXYLIGHT_E2E_NODE_IMAGE")
	if nodeImage == "" {
		nodeImage = "kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a"
	}
	h.writeJSON("cluster.json", map[string]any{"kind": "v0.30.0", "node_image": nodeImage})
	h.must(time.Minute, kind, "version")
	t.Cleanup(func() {
		// Never export Secrets or kubeconfig into uploaded diagnostics.
		h.command(time.Minute, "docker", "logs", h.id+"-control-plane", "--tail=100")
		h.command(time.Minute, "docker", "exec", h.id+"-control-plane", "crictl", "ps", "-a")
		h.command(time.Minute, "kubectl", "--kubeconfig", c.kubeconfig, "-n", "proxylight", "logs", "deployment/proxylight", "--all-containers=true", "--tail=200")
		h.command(time.Minute, "kubectl", "--kubeconfig", c.kubeconfig, "-n", "proxylight", "logs", "deployment/shadow", "--tail=100")
		h.command(time.Minute, "kubectl", "--kubeconfig", c.kubeconfig, "get", "pods,services,endpointslices,ingresses,events", "-A", "-o", "wide")
		if _, err := h.command(3*time.Minute, kind, "delete", "cluster", "--name", h.id); err != nil {
			// Docker Desktop can miss the first forced-stop exit event.
			h.command(time.Minute, "docker", "stop", "--timeout", "20", h.id+"-control-plane")
			h.cleanupCommand(3*time.Minute, kind, "delete", "cluster", "--name", h.id)
		}
		remaining := h.must(time.Minute, "docker", "ps", "-aq", "--filter", "label=io.x-k8s.kind.cluster="+h.id)
		if remaining != "" {
			t.Error("kind node containers remain: " + remaining)
		}
	})
	// Cold Docker Desktop storage may delay etcd beyond kubeadm's default 4m.
	// kubeadm 1.34 converts this v1beta3 field to its component health timeout.
	kindConfig := filepath.Join(h.work, "kind.yaml")
	h.write(kindConfig, []byte("kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n  - role: control-plane\n    kubeadmConfigPatches:\n      - |\n        kind: ClusterConfiguration\n        apiServer:\n          timeoutForControlPlane: 8m0s\n"))
	h.must(12*time.Minute, kind, "create", "cluster", "--name", h.id, "--kubeconfig", c.kubeconfig, "--config", kindConfig, "--image", nodeImage, "--wait", "180s", "--retain")
	h.must(time.Minute, "docker", "image", "inspect", nodeImage)
	c.k("version", "-o", "json")
	h.must(3*time.Minute, kind, "load", "docker-image", h.image, "--name", h.id)
	c.k("apply", "-f", "deploy/kubernetes/crd.yaml")
	c.k("wait", "--for=condition=Established", "crd/proxypolicies.proxylight.io", "--timeout=60s")
	b, err := os.ReadFile(filepath.Join(h.root, "deploy/kubernetes/controller.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.ReplaceAll(b, []byte("proxylight:local"), []byte(h.image))
	controllerFile := filepath.Join(h.work, "controller.yaml")
	h.write(controllerFile, b)
	deniedFile := filepath.Join(h.work, "denied.yaml")
	h.write(deniedFile, bytes.ReplaceAll(b, []byte("verbs: [get, list, watch]"), []byte("verbs: [get]")))
	c.k("apply", "-f", deniedFile)
	h.eventually("controller Pod created and running", 2*time.Minute, func() error {
		c.pod = c.k("-n", "proxylight", "get", "pod", "-l", "app=proxylight", "-o", `jsonpath={.items[?(@.status.phase=="Running")].metadata.name}`)
		if c.pod == "" {
			return fmt.Errorf("Deployment has not created a running Pod yet")
		}
		return nil
	})
	c.admin = "http://" + h.portForward(c.kubeconfig, "pod/"+c.pod, 9090)
	h.eventually("RBAC denial keeps initial readiness false", 30*time.Second, func() error {
		if err := expect(c.admin+"/readyz", 503, ""); err != nil {
			return err
		}
		m, err := fetchMetrics(c.admin + "/metrics")
		if err == nil && metric(m, "proxylight_kubernetes_errors_total", `operation="list_watch"`) == 0 {
			return fmt.Errorf("RBAC errors not observed")
		}
		return err
	})
	c.k("apply", "-f", controllerFile)
	c.k("-n", "proxylight", "rollout", "status", "deployment/proxylight", "--timeout=120s")
	h.eventually("RBAC recovery publishes initial snapshot", 30*time.Second, func() error { return expect(c.admin+"/readyz", 200, "") })
	b, err = os.ReadFile(filepath.Join(h.root, "deploy/kubernetes/demo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	demoFile := filepath.Join(h.work, "demo.yaml")
	h.write(demoFile, bytes.ReplaceAll(b, []byte("proxylight:local"), []byte(h.image)))
	c.k("apply", "-f", demoFile)
	for _, deployment := range []string{"primary", "shadow"} {
		c.k("-n", "proxylight", "rollout", "status", "deployment/"+deployment, "--timeout=120s")
	}
	c.base = "http://" + h.portForward(c.kubeconfig, "pod/"+c.pod, 8080)
	c.waitRoute("named Service port and Prefix", "/api/orders", 200, `"service":"primary"`)
	c.waitRoute("Prefix segment boundary", "/apix", 404, "")
	h.eventually("Kubernetes mirror completion", 30*time.Second, func() error {
		if err := c.route("/api/orders", 200, `"service":"primary"`); err != nil {
			return err
		}
		m, err := fetchMetrics(c.admin + "/metrics")
		if err == nil && metric(m, "proxylight_mirror_events_total", `event="completed"`, `reason="success"`) == 0 {
			return fmt.Errorf("mirror not completed")
		}
		return err
	})
	shadowLogs := c.k("-n", "proxylight", "logs", "deployment/shadow")
	if !strings.Contains(shadowLogs, "path=/api/orders") {
		t.Fatal("no shadow request log")
	}
	c.apply("ingress", ingress("other", "/api"))
	c.waitRoute("foreign IngressClass ignored", "/api/orders", 404, "")
	c.apply("ingress", ingress("proxylight", "/api"))
	c.waitRoute("class restored", "/api/orders", 200, `"service":"primary"`)
	exact := ingress("proxylight", "/api")
	exact["metadata"].(map[string]any)["name"] = "exact"
	paths := exact["spec"].(map[string]any)["rules"].([]any)[0].(map[string]any)["http"].(map[string]any)["paths"].([]any)
	p := paths[0].(map[string]any)
	p["pathType"] = "Exact"
	p["path"] = "/api/orders"
	p["backend"].(map[string]any)["service"].(map[string]any)["name"] = "shadow"
	c.apply("exact", exact)
	c.waitRoute("Exact route selected", "/api/orders", 200, `"service":"shadow"`)
	c.waitRoute("Exact does not match descendants", "/api/orders/1", 200, `"service":"primary"`)
	c.k("-n", "proxylight", "delete", "ingress", "exact")
	c.waitRoute("Exact removal restores Prefix", "/api/orders", 200, `"service":"primary"`)
	c.k("-n", "proxylight", "scale", "deployment/primary", "--replicas=0")
	c.waitRoute("empty ready EndpointSlice returns 503", "/api/orders", 503, "")
	c.k("-n", "proxylight", "scale", "deployment/primary", "--replicas=1")
	c.k("-n", "proxylight", "rollout", "status", "deployment/primary", "--timeout=120s")
	c.waitRoute("EndpointSlice recovery", "/api/orders", 200, `"service":"primary"`)
	c.apply("policy", policy(1, []any{map[string]any{"name": "X-E2E", "type": "exact", "value": "yes"}}))
	c.waitRoute("policy predicates applied", "/api/orders", 404, "")
	h.eventually("matching policy request", 30*time.Second, func() error {
		code, _, err := request(httpClient, "GET", c.base+"/api/orders", "", map[string]string{"Host": "demo.example.test", "X-E2E": "yes"})
		if err == nil && code != 200 {
			return fmt.Errorf("status %d", code)
		}
		return err
	})
	c.k("-n", "proxylight", "delete", "proxypolicy", "demo-shadow")
	c.waitRoute("policy deletion removes predicates", "/api/orders", 200, `"service":"primary"`)
	m, _ := fetchMetrics(c.admin + "/metrics")
	completed := metric(m, "proxylight_mirror_events_total", `event="selected"`)
	for i := 0; i < 5; i++ {
		if err := c.route("/api/orders", 200, `"service":"primary"`); err != nil {
			t.Fatal(err)
		}
	}
	m, _ = fetchMetrics(c.admin + "/metrics")
	if metric(m, "proxylight_mirror_events_total", `event="selected"`) != completed {
		t.Fatal("deleted policy still mirrors requests")
	}
	invalid := policy(2, nil)
	data, _ := json.Marshal(invalid)
	file := filepath.Join(h.work, "invalid-policy.json")
	h.write(file, data)
	if out, err := h.command(time.Minute, "kubectl", "--kubeconfig", c.kubeconfig, "apply", "-f", file); err == nil || !strings.Contains(out, "ratio") {
		t.Fatalf("CRD failed to reject ratio: %v %s", err, out)
	}
	m, _ = fetchMetrics(c.admin + "/metrics")
	rejections := metric(m, "proxylight_kubernetes_errors_total", `operation="reconcile"`)
	c.apply("policy", policy(1, []any{map[string]any{"name": "X-E2E", "type": "regex", "value": "["}}))
	h.eventually("invalid regex retains published snapshot", 30*time.Second, func() error {
		if err := c.route("/api/orders", 200, `"service":"primary"`); err != nil {
			return err
		}
		m, err := fetchMetrics(c.admin + "/metrics")
		if err == nil && metric(m, "proxylight_kubernetes_errors_total", `operation="reconcile"`) <= rejections {
			return fmt.Errorf("candidate not rejected")
		}
		return err
	})
	c.k("-n", "proxylight", "delete", "proxypolicy", "demo-shadow")
	c.apiOutage()
	c.apply("ingress", ingress("proxylight", "/v2"))
	c.waitRoute("Ingress update adds new path", "/v2/orders", 200, `"service":"primary"`)
	c.waitRoute("Ingress update removes old path", "/api/orders", 404, "")
	c.k("-n", "proxylight", "delete", "ingress", "demo")
	c.waitRoute("Ingress deletion", "/v2/orders", 404, "")
	c.apply("ingress", ingress("proxylight", "/api"))
	c.waitRoute("Ingress recreation", "/api/orders", 200, `"service":"primary"`)
	c.tlsRotation()
}

func (c *cluster) apiOutage() {
	h := c.h
	podIP := c.k("-n", "proxylight", "get", "pod", c.pod, "-o", "jsonpath={.status.podIP}")
	apiIP := c.k("-n", "default", "get", "endpointslice", "-l", "kubernetes.io/service-name=kubernetes", "-o", "jsonpath={.items[0].endpoints[0].addresses[0]}")
	apiPort := c.k("-n", "default", "get", "endpointslice", "-l", "kubernetes.io/service-name=kubernetes", "-o", "jsonpath={.items[0].ports[0].port}")
	if net.ParseIP(podIP) == nil || net.ParseIP(apiIP) == nil {
		h.t.Fatal("invalid Pod/API IP for scoped fault injection")
	}
	node := c.k("-n", "proxylight", "get", "pod", c.pod, "-o", "jsonpath={.spec.nodeName}")
	rule := []string{"INPUT", "-s", podIP, "-d", apiIP, "-p", "tcp", "--dport", apiPort, "-j", "REJECT", "--reject-with", "tcp-reset"}
	m, _ := fetchMetrics(c.admin + "/metrics")
	resources := []string{"ingressclasses", "ingresses", "services", "endpointslices", "secrets", "proxypolicies"}
	before := map[string]float64{}
	for _, resource := range resources {
		before[resource] = metric(m, "proxylight_kubernetes_errors_total", `operation="list_watch"`, `resource="`+resource+`"`)
	}
	h.must(time.Minute, "docker", append([]string{"exec", node, "iptables", "-I"}, append([]string{rule[0], "1"}, rule[1:]...)...)...)
	blocked := true
	restore := func() {
		if blocked {
			h.cleanupCommand(time.Minute, "docker", append([]string{"exec", node, "iptables", "-D"}, rule...)...)
			blocked = false
		}
	}
	defer restore()
	// Existing watches can remain idle until their 60s server-side timeout.
	h.eventually("API outage observed while primary stays available", 90*time.Second, func() error {
		if err := c.route("/api/orders", 200, `"service":"primary"`); err != nil {
			return err
		}
		if err := expect(c.admin+"/readyz", 200, ""); err != nil {
			return err
		}
		m, err := fetchMetrics(c.admin + "/metrics")
		if err == nil {
			for _, resource := range resources {
				if metric(m, "proxylight_kubernetes_errors_total", `operation="list_watch"`, `resource="`+resource+`"`) <= before[resource] {
					return fmt.Errorf("%s API watch not yet interrupted", resource)
				}
			}
		}
		return err
	})
	c.apply("ingress", ingress("proxylight", "/offline"))
	if err := c.route("/api/orders", 200, `"service":"primary"`); err != nil {
		h.t.Fatal(err)
	}
	if err := c.route("/offline/orders", 404, ""); err != nil {
		h.t.Fatal(err)
	}
	restore()
	c.waitRoute("API reconnect applies changes made during outage", "/offline/orders", 200, `"service":"primary"`)
	c.waitRoute("API reconnect retires old route", "/api/orders", 404, "")
}

func (c *cluster) tlsRotation() {
	h := c.h
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		h.t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "proxyLight E2E CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		h.t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		h.t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	makeSecret := func(serial int64, valid bool) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			h.t.Fatal(err)
		}
		leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{"demo.example.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(12 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
		if err != nil {
			h.t.Fatal(err)
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			h.t.Fatal(err)
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		if !valid {
			certPEM = []byte("invalid test certificate")
		}
		c.apply("secret", map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "demo-tls", "namespace": "proxylight"}, "type": "kubernetes.io/tls", "data": map[string][]byte{"tls.crt": certPEM, "tls.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})}})
	}
	makeSecret(2, true)
	ing := ingress("proxylight", "/api")
	ing["spec"].(map[string]any)["tls"] = []any{map[string]any{"hosts": []string{"demo.example.test"}, "secretName": "demo-tls"}}
	c.apply("ingress", ing)
	c.patch("deployment", "proxylight", map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "proxy", "image": h.image, "args": []string{"-source=kubernetes", "-config=/config/bootstrap.yaml", "-kube-tls"}}}}}}})
	c.k("-n", "proxylight", "rollout", "status", "deployment/proxylight", "--timeout=120s")
	// rollout may finish while the previous Pod is still terminating.
	var pods struct {
		Items []struct {
			Metadata struct {
				Name              string
				DeletionTimestamp *string
			}
			Status struct{ Phase string }
		}
	}
	if err := json.Unmarshal([]byte(c.k("-n", "proxylight", "get", "pods", "-l", "app=proxylight", "-o", "json")), &pods); err != nil {
		h.t.Fatal(err)
	}
	c.pod = ""
	for _, pod := range pods.Items {
		if pod.Metadata.DeletionTimestamp == nil && pod.Status.Phase == "Running" {
			c.pod = pod.Metadata.Name
		}
	}
	if c.pod == "" {
		h.t.Fatal("no non-terminating controller Pod after TLS rollout")
	}
	c.admin = "http://" + h.portForward(c.kubeconfig, "pod/"+c.pod, 9090)
	address := h.portForward(c.kubeconfig, "pod/"+c.pod, 8080)
	check := func(serial int64) error {
		transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "demo.example.test", MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
		req, _ := http.NewRequest("GET", "https://"+address+"/api/orders", nil)
		req.Host = "demo.example.test"
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.ProtoMajor != 2 || resp.TLS.PeerCertificates[0].SerialNumber.Int64() != serial {
			return fmt.Errorf("TLS status=%d protocol=%s serial=%s", resp.StatusCode, resp.Proto, resp.TLS.PeerCertificates[0].SerialNumber)
		}
		return nil
	}
	h.eventually("trusted TLS and HTTP/2", 30*time.Second, func() error { return check(2) })
	before := c.k("-n", "proxylight", "get", "pod", c.pod, "-o", "jsonpath={.metadata.uid}:{.status.containerStatuses[0].restartCount}")
	makeSecret(3, true)
	h.eventually("TLS Secret rotation without restart", 30*time.Second, func() error { return check(3) })
	m, _ := fetchMetrics(c.admin + "/metrics")
	rejections := metric(m, "proxylight_kubernetes_errors_total", `operation="reconcile"`)
	makeSecret(4, false)
	h.eventually("invalid TLS Secret preserves certificate", 30*time.Second, func() error {
		if err := check(3); err != nil {
			return err
		}
		m, err := fetchMetrics(c.admin + "/metrics")
		if err == nil && metric(m, "proxylight_kubernetes_errors_total", `operation="reconcile"`) <= rejections {
			return fmt.Errorf("TLS rejection not observed")
		}
		return err
	})
	after := c.k("-n", "proxylight", "get", "pod", c.pod, "-o", "jsonpath={.metadata.uid}:{.status.containerStatuses[0].restartCount}")
	if before != after {
		h.t.Fatalf("TLS rotation restarted controller: %s -> %s", before, after)
	}
	makeSecret(5, true)
	h.eventually("TLS recovery after invalid Secret", 30*time.Second, func() error { return check(5) })
	m, _ = fetchMetrics(c.admin + "/metrics")
	h.write(filepath.Join(h.dir, "metrics.prom"), []byte(m))
}
