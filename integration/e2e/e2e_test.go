// Package e2e exercises real Docker and Kubernetes resources. It is opt-in.
package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

type harness struct {
	t                          *testing.T
	root, dir, work, id, image string
	mu                         sync.Mutex
	sequence                   int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	if os.Getenv("PROXYLIGHT_E2E") != "1" {
		t.Skip("set PROXYLIGHT_E2E=1 to create an isolated Docker/kind test environment")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("pl-%s-%d", strings.ToLower(strings.TrimPrefix(t.Name(), "Test")), time.Now().UnixNano())
	h := &harness{t: t, root: root, id: id, image: "proxylight:e2e"}
	h.dir = filepath.Join(root, ".cache", "e2e", id)
	h.work = filepath.Join(h.dir, "work")
	if err := os.MkdirAll(h.work, 0700); err != nil {
		t.Fatal(err)
	}
	t.Logf("artifacts: %s", h.dir)
	manifest := map[string]any{"started_utc": time.Now().UTC(), "id": id, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "image": h.image}
	for _, tool := range []string{"docker", "kubectl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatal(err)
		}
	}
	head, _ := h.command(time.Minute, "git", "-c", "safe.directory="+root, "rev-parse", "HEAD")
	status, _ := h.command(time.Minute, "git", "-c", "safe.directory="+root, "status", "--short")
	manifest["base_commit"] = strings.TrimSpace(head)
	manifest["working_tree_status"] = status
	// Include untracked implementation files; HEAD alone does not identify this checkout.
	hash := sha256.New()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "bin") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if strings.HasSuffix(rel, ".exe") || strings.HasPrefix(filepath.ToSlash(rel), "bench/results/") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%s\x00%d\x00", filepath.ToSlash(rel), len(b))
		hash.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest["source_sha256"] = hex.EncodeToString(hash.Sum(nil))
	h.writeJSON("manifest.json", manifest)
	h.must(time.Minute, "docker", "version", "--format", "{{json .}}")
	t.Cleanup(func() {
		if err := os.RemoveAll(h.work); err != nil {
			t.Errorf("remove temporary credentials/configs: %v", err)
		}
		h.writeJSON("result.json", map[string]any{"finished_utc": time.Now().UTC(), "passed": !t.Failed()})
	})
	if os.Getenv("PROXYLIGHT_E2E_SKIP_BUILD") != "1" {
		h.must(10*time.Minute, "docker", "build", "-t", h.image, ".")
	}
	h.must(time.Minute, "docker", "image", "inspect", h.image)
	return h
}

func (h *harness) writeJSON(name string, v any) {
	h.t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		h.t.Fatal(err)
	}
	h.write(filepath.Join(h.dir, name), b)
}
func (h *harness) write(path string, b []byte) {
	h.t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) command(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = h.root
	h.mu.Lock()
	h.sequence++
	n := h.sequence
	h.mu.Unlock()
	// Test credentials live only in temporary files, never command arguments.
	log, err := os.Create(filepath.Join(h.dir, fmt.Sprintf("%03d-%s.log", n, filepath.Base(name))))
	if err != nil {
		return "", err
	}
	defer log.Close()
	fmt.Fprintf(log, "%s %s\n", name, strings.Join(args, " "))
	var out bytes.Buffer
	writer := io.MultiWriter(log, &out)
	cmd.Stdout, cmd.Stderr = writer, writer
	err = cmd.Run()
	fmt.Fprintf(log, "\nerror: %v\n", err)
	return out.String(), err
}
func (h *harness) must(timeout time.Duration, name string, args ...string) string {
	h.t.Helper()
	out, err := h.command(timeout, name, args...)
	if err != nil {
		if len(out) > 6000 {
			out = out[:1500] + "\n... full output saved in command log ...\n" + out[len(out)-4500:]
		}
		h.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(out)
}
func (h *harness) cleanupCommand(timeout time.Duration, name string, args ...string) {
	h.t.Helper()
	out, err := h.command(timeout, name, args...)
	if err != nil {
		h.t.Errorf("cleanup %s %v: %v\n%s", name, args, err, out)
	}
}
func (h *harness) eventually(label string, timeout time.Duration, check func() error) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	var err error
	for {
		err = check()
		if err == nil {
			h.t.Logf("PASS: %s", label)
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s: %v", label, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func request(client *http.Client, method, url, body string, headers map[string]string) (int, []byte, error) {
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, b, err
}

var httpClient = &http.Client{Timeout: 3 * time.Second}

func expect(url string, status int, contains string) error {
	code, b, err := request(httpClient, "GET", url, "", nil)
	if err != nil {
		return err
	}
	if code != status || !bytes.Contains(b, []byte(contains)) {
		return fmt.Errorf("GET %s: status=%d body=%.300s", url, code, b)
	}
	return nil
}
func metric(text, name string, labels ...string) float64 {
	var total float64
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, name+"{") && !strings.HasPrefix(line, name+" ") {
			continue
		}
		match := true
		for _, l := range labels {
			if !strings.Contains(line, l) {
				match = false
			}
		}
		if match {
			fields := strings.Fields(line)
			if len(fields) > 1 {
				var value float64
				fmt.Sscan(fields[len(fields)-1], &value)
				total += value
			}
		}
	}
	return total
}
func fetchMetrics(url string) (string, error) {
	code, b, err := request(httpClient, "GET", url, "", nil)
	if err != nil {
		return "", err
	}
	if code != 200 {
		return "", fmt.Errorf("metrics status %d", code)
	}
	return string(b), nil
}

// portForward chooses its own free local port; kubectl owns it until cleanup.
func (h *harness) portForward(kubeconfig, resource string, remote int) string {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", kubeconfig, "-n", "proxylight", "port-forward", "--address=127.0.0.1", resource, fmt.Sprintf(":%d", remote))
	cmd.Dir = h.root
	log, err := os.Create(filepath.Join(h.dir, fmt.Sprintf("forward-%d-%d.log", remote, time.Now().UnixNano())))
	if err != nil {
		h.t.Fatal(err)
	}
	reader, writer := io.Pipe()
	cmd.Stdout = io.MultiWriter(log, writer)
	cmd.Stderr = log
	if err = cmd.Start(); err != nil {
		cancel()
		reader.Close()
		writer.Close()
		log.Close()
		h.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); writer.Close() }()
	h.t.Cleanup(func() {
		cancel()
		reader.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			h.t.Error("port-forward did not stop")
		}
		log.Close()
	})
	addr := make(chan string, 1)
	go func() {
		b := make([]byte, 1024)
		var output string
		sent := false
		for {
			n, err := reader.Read(b)
			if !sent {
				output += string(b[:n])
				if i := strings.Index(output, "Forwarding from 127.0.0.1:"); i >= 0 {
					rest := output[i+len("Forwarding from "):]
					if j := strings.Index(rest, " ->"); j >= 0 {
						addr <- rest[:j]
						sent = true
						output = ""
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	select {
	case a := <-addr:
		return a
	case err := <-done:
		h.t.Fatalf("port-forward: %v", err)
	case <-time.After(30 * time.Second):
		h.t.Fatal("port-forward startup timeout")
	}
	return ""
}

func TestCompose(t *testing.T) {
	h := newHarness(t)
	b, err := os.ReadFile(filepath.Join(h.root, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err = yaml.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	services := spec["services"].(map[string]any)
	for _, name := range []string{"proxy", "primary", "canary", "shadow"} {
		svc := services[name].(map[string]any)
		delete(svc, "build")
		svc["image"] = h.image
	}
	proxy := services["proxy"].(map[string]any)
	proxy["ports"] = []string{"127.0.0.1::8080", "127.0.0.1::9090"}
	proxy["environment"] = map[string]string{"PROXYLIGHT_ADMIN_TOKEN": ""}
	configDir := filepath.Join(h.work, "configs")
	if err = os.MkdirAll(configDir, 0755); err != nil {
		t.Fatal(err)
	}
	configBytes, err := os.ReadFile(filepath.Join(h.root, "configs", "mirroring.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	configBytes = bytes.ReplaceAll(configBytes, []byte("ratio: 0.1"), []byte("ratio: 1"))
	configPath := filepath.Join(configDir, "mirroring.yaml")
	h.write(configPath, configBytes)
	if err = os.Chmod(configPath, 0644); err != nil {
		t.Fatal(err)
	}
	proxy["volumes"] = []string{filepath.ToSlash(configDir) + ":/configs:ro"}
	services["prometheus"].(map[string]any)["ports"] = []string{"127.0.0.1::9090"}
	graf := services["grafana"].(map[string]any)
	graf["ports"] = []string{"127.0.0.1::3000"}
	// This disposable database does not need disk persistence or fsync overhead.
	graf["tmpfs"] = []string{"/var/lib/grafana:uid=472,gid=0,mode=0755"}
	graf["environment"] = map[string]string{"GF_AUTH_ANONYMOUS_ENABLED": "true", "GF_AUTH_ANONYMOUS_ORG_ROLE": "Viewer"}
	b, err = yaml.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(h.work, "compose.yaml")
	h.write(file, b)
	compose := func(args ...string) []string {
		return append([]string{"compose", "--project-directory", h.root, "-p", h.id, "-f", file}, args...)
	}
	t.Cleanup(func() {
		h.command(time.Minute, "docker", compose("logs", "--no-color")...)
		h.command(time.Minute, "docker", compose("ps", "--all", "--format", "json")...)
		h.cleanupCommand(2*time.Minute, "docker", compose("down", "--volumes", "--remove-orphans", "--timeout", "20")...)
		remaining := h.must(time.Minute, "docker", "ps", "-aq", "--filter", "label=com.docker.compose.project="+h.id)
		if remaining != "" {
			t.Error("Compose containers remain: " + remaining)
		}
	})
	h.must(time.Minute, "docker", compose("config", "--quiet")...)
	h.must(10*time.Minute, "docker", compose("up", "-d", "--no-build")...)
	address := func(service string, port int) string {
		return "http://" + h.must(time.Minute, "docker", compose("port", service, fmt.Sprint(port))...)
	}
	base, admin, prom, grafana := address("proxy", 8080), address("proxy", 9090), address("prometheus", 9090), address("grafana", 3000)
	h.eventually("Compose readiness", time.Minute, func() error { return expect(admin+"/readyz", 200, "") })
	h.eventually("primary route", time.Minute, func() error { return expect(base+"/api/orders", 200, `"service":"primary-v1"`) })
	code, body, err := request(httpClient, "POST", base+"/api/orders?q=one&q=two", `{"order":1}`, map[string]string{"Content-Type": "application/json"})
	var echo struct{ Body, Query, Service string }
	decodeErr := json.Unmarshal(body, &echo)
	if err != nil || decodeErr != nil || code != 200 || echo.Query != "q=one&q=two" || echo.Body != `{"order":1}` || echo.Service != "primary-v1" {
		t.Fatalf("body/query forwarding: %d %s %v", code, body, err)
	}
	code, body, err = request(httpClient, "GET", base+"/api/orders", "", map[string]string{"X-Release": "canary"})
	if err != nil || code != 200 || !bytes.Contains(body, []byte(`"service":"canary-v2"`)) {
		t.Fatalf("canary: %d %s %v", code, body, err)
	}
	h.eventually("mirror delivery", time.Minute, func() error {
		m, err := fetchMetrics(admin + "/metrics")
		if err != nil {
			return err
		}
		if metric(m, "proxylight_mirror_events_total", `event="completed"`, `reason="success"`) < 1 {
			return fmt.Errorf("no successful shadow completion")
		}
		return nil
	})
	logs := h.must(time.Minute, "docker", compose("logs", "shadow")...)
	if !strings.Contains(logs, "path=/api/orders") {
		t.Fatal("shadow request absent from logs")
	}
	h.eventually("Prometheus scrape", time.Minute, func() error { return expect(prom+`/api/v1/query?query=up%7Bjob%3D%22proxylight%22%7D`, 200, `"1"`) })
	h.eventually("Grafana database", 5*time.Minute, func() error { return expect(grafana+"/api/health", 200, `"database": "ok"`) })
	h.eventually("Grafana dashboard provisioning", time.Minute, func() error { return expect(grafana+"/api/dashboards/uid/proxylight", 200, `"title":"proxyLight"`) })
	h.eventually("Grafana datasource provisioning", time.Minute, func() error { return expect(grafana+"/api/datasources/uid/prometheus", 200, `http://prometheus:9090`) })
	h.must(time.Minute, "docker", compose("stop", "shadow")...)
	before, _ := fetchMetrics(admin + "/metrics")
	errorsBefore := metric(before, "proxylight_mirror_events_total", `event="error"`)
	h.eventually("shadow failure leaves primary working", time.Minute, func() error {
		if err := expect(base+"/api/orders", 200, `"service":"primary-v1"`); err != nil {
			return err
		}
		m, err := fetchMetrics(admin + "/metrics")
		if err == nil && metric(m, "proxylight_mirror_events_total", `event="error"`) <= errorsBefore {
			return fmt.Errorf("shadow error not observed")
		}
		return err
	})
	h.must(time.Minute, "docker", compose("start", "shadow")...)
	// Change only this run's mounted configuration, without changing the repo example.
	reloaded := bytes.ReplaceAll(configBytes, []byte("upstream: primary"), []byte("upstream: canary"))
	h.write(configPath, reloaded)
	h.eventually("valid automatic reload", 15*time.Second, func() error { return expect(base+"/api/orders", 200, `"service":"canary-v2"`) })
	before, _ = fetchMetrics(admin + "/metrics")
	failedBefore := metric(before, "proxylight_config_reload_total", `outcome="error"`)
	h.write(configPath, []byte("version: 1\nunknown_e2e_field: true\n"))
	h.eventually("invalid reload retains snapshot", 15*time.Second, func() error {
		if err := expect(base+"/api/orders", 200, `"service":"canary-v2"`); err != nil {
			return err
		}
		m, err := fetchMetrics(admin + "/metrics")
		if err == nil && metric(m, "proxylight_config_reload_total", `outcome="error"`) <= failedBefore {
			return fmt.Errorf("reload rejection not observed")
		}
		return err
	})
	m, _ := fetchMetrics(admin + "/metrics")
	h.write(filepath.Join(h.dir, "metrics.prom"), []byte(m))
	// Grafana may need its full shutdown grace; still require every service to exit cleanly.
	h.must(2*time.Minute, "docker", compose("stop", "--timeout", "60")...)
	for _, id := range strings.Fields(h.must(time.Minute, "docker", compose("ps", "--all", "-q")...)) {
		state := h.must(time.Minute, "docker", "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", id)
		if state != "exited 0" {
			t.Errorf("container %s shutdown: %s", id, state)
		}
	}
}
