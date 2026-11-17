// bench runs isolated, resumable Docker experiments. No production credentials are used.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"proxylight/internal/benchdata"
	"proxylight/internal/config"
)

const k6Image = "grafana/k6:1.3.0@sha256:3ddc8b1a33a2c3d8edc6e99b6a762ae36cba08788463458f5e6a7703e14eb77d"
const appImage = "proxylight:bench"

type runner struct {
	imageRef                                                   string
	suite                                                      string
	applicationChanged                                         bool
	cpuCount                                                   int
	ctx                                                        context.Context
	root, dir, work, id, token, admin, volume, network, loader string
	mu                                                         sync.Mutex
	seq                                                        int
	results                                                    []result
	capacity                                                   map[string]int
	manifest                                                   map[string]any
	currentCase, currentPhase                                  string
	completedCases                                             int
}
type scenario struct {
	ID, Group, Protocol, Matcher, Shadow string
	Pair, Repeat, Routes, RPS, Body      int
	Ratio                                float64
	Warm, Measure                        time.Duration
	Reload, Profile, Soak                bool
}
type result struct {
	Scenario                                              scenario `json:"scenario"`
	Valid                                                 bool     `json:"valid"`
	InvalidReasons                                        []string `json:"invalid_reasons"`
	P50, P95, P99, Achieved, ErrorRate, DroppedIterations float64
	Before, After                                         map[string]float64
	MaxGeneratorCPU                                       float64
	MaxQueue, MaxBuffer, MaxRSS                           float64
	MirrorDrop                                            *float64
	MirrorError, MirrorSuccess                            *float64
	SamplingFraction                                      *float64
	DrainComplete                                         bool
	DurationSeconds                                       float64
	SoakBefore, SoakAfter                                 map[string]float64
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() (runErr error) {
	suite := flag.String("suite", "smoke", "smoke, full, profile or acceptance")
	out := flag.String("out", "bench/results", "artifact parent directory")
	resume := flag.String("resume", "", "resume an interrupted run directory with identical sources/image")
	build := flag.Bool("build", true, "build application image before experiments")
	changed := flag.Bool("application-changed", false, "include fresh HTTP/2, fault and reload evidence in acceptance")
	flag.Parse()
	releasePower, err := preventIdleSleep()
	if err != nil {
		return err
	}
	defer releasePower()
	if *suite != "smoke" && *suite != "full" && *suite != "profile" && *suite != "acceptance" {
		return fmt.Errorf("unknown suite %q", *suite)
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return fmt.Errorf("run from repository root: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := &runner{ctx: ctx, root: root, id: fmt.Sprintf("pl-bench-%d", time.Now().UnixNano()), capacity: map[string]int{}, manifest: map[string]any{}}
	r.dir = filepath.Join(root, *out, time.Now().UTC().Format("20060102T150405Z"))
	if *resume != "" {
		r.dir, err = filepath.Abs(*resume)
		if err != nil {
			return err
		}
	}
	r.suite, r.applicationChanged = *suite, *changed
	r.work = filepath.Join(root, ".cache", "bench-work", r.id)
	// The nonroot proxy reads synthetic config/cert files through this bind mount.
	if err = os.MkdirAll(r.work, 0755); err != nil {
		return err
	}
	if err = os.MkdirAll(r.dir, 0755); err != nil {
		return err
	}
	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	defer stopHeartbeat()
	go r.heartbeat(heartbeatCtx)
	cleaned := false
	defer func() {
		if cleaned {
			return
		}
		if e := r.cleanup(); e != nil {
			fmt.Fprintln(os.Stderr, "cleanup:", e)
			runErr = errors.Join(runErr, e)
		}
	}()
	r.network = r.id
	r.volume = r.id + "-data"
	r.loader = r.id + "-load"
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return err
	}
	r.token = hex.EncodeToString(b)
	fingerprint, err := sourceHash(root)
	if err != nil {
		return err
	}
	loadScript, err := os.ReadFile(filepath.Join(root, "bench", "load", "scenario.js"))
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Join(r.work, "load"), 0755); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(r.work, "load", "scenario.js"), loadScript, 0644); err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Join(r.dir, "inputs"), 0755); err != nil {
		return err
	}
	if *resume == "" {
		if err = os.WriteFile(filepath.Join(r.dir, "inputs", "scenario.js"), loadScript, 0644); err != nil {
			return err
		}
	} else {
		archived, e := os.ReadFile(filepath.Join(r.dir, "inputs", "scenario.js"))
		if e != nil {
			return fmt.Errorf("resume requires archived generator script: %w", e)
		}
		if sha256.Sum256(archived) != sha256.Sum256(loadScript) {
			return fmt.Errorf("resume generator script differs from archived measurement input")
		}
	}
	if *build {
		if _, err = r.exec(12*time.Minute, "docker", "build", "-t", appImage, "."); err != nil {
			return err
		}
	}
	if _, err = r.exec(5*time.Minute, "docker", "pull", k6Image); err != nil {
		return err
	}
	image, err := r.exec(time.Minute, "docker", "image", "inspect", "--format", "{{.Id}}", appImage)
	if err != nil {
		return err
	}
	r.imageRef = strings.TrimSpace(image)
	if *resume != "" {
		data, err := os.ReadFile(filepath.Join(r.dir, "manifest.json"))
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &r.manifest); err != nil {
			return err
		}
		if r.manifest["source_sha256"] != fingerprint || r.manifest["image_id"] != strings.TrimSpace(image) {
			return fmt.Errorf("resume requires identical source fingerprint and image ID")
		}
		data, _ = os.ReadFile(filepath.Join(r.dir, "capacity.json"))
		json.Unmarshal(data, &r.capacity)
	} else {
		head, _ := r.exec(time.Minute, "git", "-c", "safe.directory="+root, "rev-parse", "HEAD")
		status, _ := r.exec(time.Minute, "git", "-c", "safe.directory="+root, "status", "--short")
		r.manifest = map[string]any{"started_utc": time.Now().UTC(), "suite": *suite, "source_sha256": fingerprint, "image_id": strings.TrimSpace(image), "base_commit": strings.TrimSpace(head), "working_tree_status": status, "go": runtime.Version(), "host_os": runtime.GOOS, "k6_image": k6Image, "latency_definition": "k6 http_req_duration: sending+waiting+receiving; connection/TLS setup retained separately in raw data", "warmup": "separate generator invocation; proxy/backend runtime and pools stay warm; all measured arrivals have clean counter boundaries", "bootstrap_seed": 42, "limits": map[string]any{"proxy": "CPU 0-1, 2 CPU, 512MiB, GOMEMLIMIT=384MiB", "generator": "CPU 2-3, 2 CPU, 3GiB", "primary": "CPU 4, 1 CPU, 256MiB", "shadow": "CPU 5, 1 CPU, 256MiB", "observer": "CPU 6, 1 CPU, 128MiB"}}
	}
	if err = r.acceptanceManifest(*resume != ""); err != nil {
		return err
	}
	loadSum := sha256.Sum256(loadScript)
	r.manifest["generator_script_sha256"] = hex.EncodeToString(loadSum[:])
	if err = r.save("manifest.json", r.manifest); err != nil {
		return err
	}
	if _, err = r.exec(time.Minute, "docker", "version", "--format", "{{json .}}"); err != nil {
		return err
	}
	info, err := r.exec(time.Minute, "docker", "info", "--format", "{{.NCPU}} {{.MemTotal}} {{.KernelVersion}}")
	if err != nil {
		return err
	}
	var cpus int
	var memory int64
	fmt.Sscan(info, &cpus, &memory)
	r.cpuCount = cpus
	r.manifest["docker_resources"] = strings.TrimSpace(info)
	if *suite != "smoke" && (cpus < 8 || memory < 7<<30) {
		return fmt.Errorf("full resource layout requires >=8 Docker CPUs and >=7GiB RAM, got %s", info)
	}
	if cpus < 8 {
		r.manifest["cpu_layout_note"] = "functional smoke only: CPU sets overlap on small CI runners"
	}
	r.save("manifest.json", r.manifest)
	if err = r.certificates(); err != nil {
		return err
	}
	if _, err = r.exec(time.Minute, "docker", "network", "create", "--label", "proxylight.bench="+r.id, r.network); err != nil {
		return err
	}
	if _, err = r.exec(time.Minute, "docker", "volume", "create", "--label", "proxylight.bench="+r.id, r.volume); err != nil {
		return err
	}
	_, err = r.exec(time.Minute, "docker", "run", "-d", "--name", r.loader, "--label", "proxylight.bench="+r.id, "--network", r.network, "--cpuset-cpus", r.cpus(r.generatorCPUSet()), "--cpus", strconv.Itoa(r.generatorQuota()), "--memory", "3g", "--user", "0", "-v", r.volume+":/results", "-v", filepath.Join(r.work, "load")+":/scripts:ro", "-v", r.work+":/bench:ro", "--entrypoint", "tail", k6Image, "-f", "/dev/null")
	if err != nil {
		return err
	}
	if err = r.backend("primary", "normal"); err != nil {
		return err
	}
	if err = r.backend("shadow", "normal"); err != nil {
		return err
	}
	fmt.Printf("artifacts: %s\n", r.dir)
	if *suite == "smoke" {
		err = r.smoke()
	} else if *suite == "acceptance" {
		err = r.acceptanceSuite()
	} else if *suite == "profile" {
		err = r.profileSuite()
	} else {
		err = r.full()
	}
	r.save("run-status.json", map[string]any{"finished_utc": time.Now().UTC(), "completed": err == nil, "error": fmt.Sprint(err)})
	suiteErr := err
	cleanupErr := r.cleanup()
	cleaned = true
	if cleanupErr != nil {
		return cleanupErr
	}
	r.phase("suite", "analysis")
	analysis, err := r.exec(30*time.Minute, "python", "bench/analyze.py", r.dir)
	if err == nil {
		fmt.Print(analysis)
	}
	return errors.Join(suiteErr, err)
}

func (r *runner) phase(id, phase string) {
	r.mu.Lock()
	r.currentCase = id
	r.currentPhase = phase
	r.mu.Unlock()
}
func (r *runner) heartbeat(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.mu.Lock()
			id, phase, n := r.currentCase, r.currentPhase, r.completedCases
			r.mu.Unlock()
			row := map[string]any{"time": time.Now().UTC(), "case": id, "phase": phase, "completed_cases": n}
			r.save("progress.json", row)
			fmt.Printf("HEARTBEAT %s case=%s phase=%s completed=%d\n", time.Now().UTC().Format(time.RFC3339), id, phase, n)
		}
	}
}

func sourceHash(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "bin" || d.Name() == "__pycache__" || filepath.ToSlash(path) == filepath.ToSlash(filepath.Join(root, "bench", "results"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".exe") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", filepath.ToSlash(rel), len(b))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}
func (r *runner) save(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(r.dir, name)
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0600)
}
func (r *runner) exec(timeout time.Duration, name string, args ...string) (string, error) {
	return r.command(r.ctx, timeout, name, args...)
}
func (r *runner) command(parent context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = r.root
	cmd.Env = append(os.Environ(), "PROXYLIGHT_ADMIN_TOKEN="+r.token)
	out, err := cmd.CombinedOutput()
	r.mu.Lock()
	r.seq++
	n := r.seq
	r.mu.Unlock()
	os.MkdirAll(filepath.Join(r.dir, "commands"), 0755)
	os.WriteFile(filepath.Join(r.dir, "commands", fmt.Sprintf("%s-%04d.log", r.id, n)), []byte(name+" "+strings.Join(args, " ")+"\n"+string(out)+"\nerror: "+fmt.Sprint(err)), 0600)
	if err != nil {
		message := string(out)
		if len(message) > 2500 {
			message = message[len(message)-2500:]
		}
		return string(out), fmt.Errorf("%s %v: %w: %s", name, args, err, message)
	}
	return string(out), nil
}
func (r *runner) remove(name string) {
	r.command(context.Background(), time.Minute, "docker", "rm", "-f", "-v", name)
}
func (r *runner) cleanup() error {
	r.phase("suite", "cleanup")
	// Names are unique to this invocation. Never prune or stop unrelated resources.
	for _, suffix := range []string{"-observe", "-proxy", "-primary", "-shadow", "-load"} {
		r.command(context.Background(), time.Minute, "docker", "logs", "--tail", "100", r.id+suffix)
		r.command(context.Background(), time.Minute, "docker", "inspect", "--format", "{{json .State}}", r.id+suffix)
		r.remove(r.id + suffix)
	}
	var errs []error
	for _, args := range [][]string{{"network", "rm", r.network}, {"volume", "rm", r.volume}} {
		if args[2] != "" {
			if _, err := r.command(context.Background(), time.Minute, "docker", args...); err != nil {
				errs = append(errs, err)
			}
		}
	}
	check, err := r.command(context.Background(), time.Minute, "docker", "ps", "-aq", "--filter", "label=proxylight.bench="+r.id)
	if err != nil {
		errs = append(errs, err)
	} else if strings.TrimSpace(check) != "" {
		errs = append(errs, fmt.Errorf("owned containers remain: %s", check))
	}
	// work is constructed below the absolute repository root, never from user input.
	if rel, err := filepath.Rel(r.root, r.work); err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
		if err = os.RemoveAll(r.work); err != nil {
			errs = append(errs, err)
		}
	} else {
		errs = append(errs, fmt.Errorf("refusing cleanup outside workspace"))
	}
	writeErr := r.save("cleanup-"+r.id+".json", map[string]any{"finished_utc": time.Now().UTC(), "error": fmt.Sprint(errors.Join(errs...)), "passed": len(errs) == 0})
	return errors.Join(append(errs, writeErr)...)
}
func (r *runner) backend(name, mode string) error {
	r.remove(r.id + "-" + name)
	delay, status := "10ms", "200"
	if mode == "slow" {
		delay = "100ms"
	}
	if mode == "timeout" {
		delay = "2s"
	}
	if mode == "500" {
		status = "500"
	}
	cpu := "4"
	if name == "shadow" {
		cpu = "5"
	}
	_, err := r.exec(time.Minute, "docker", "run", "-d", "--name", r.id+"-"+name, "--label", "proxylight.bench="+r.id, "--network", r.network, "--network-alias", name, "--cpuset-cpus", r.cpus(cpu), "--cpus", "1", "--memory", "256m", "--entrypoint", "/usr/local/bin/fixture", "-e", "FIXTURE_BENCH=1", "-e", "FIXTURE_DELAY="+delay, "-e", "FIXTURE_STATUS="+status, r.imageRef)
	if err == nil && mode == "unavailable" {
		_, err = r.exec(time.Minute, "docker", "stop", "--timeout", "10", r.id+"-"+name)
	}
	return err
}
func (r *runner) certificates() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "proxyLight synthetic benchmark CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(7 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		return err
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(r.work, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		return err
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"proxy", "bench.test", "localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(7 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err = x509.CreateCertificate(rand.Reader, leaf, ca, &serverKey.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(r.work, "server.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.work, "server.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0644)
}
func configuration(s scenario) config.Config {
	c := config.Config{Version: 1, Server: config.Server{Listen: ":8080", RouterMode: s.Matcher}, Admin: config.Admin{Listen: ":9090", TokenEnv: "PROXYLIGHT_ADMIN_TOKEN", Pprof: s.Profile || s.Soak}, Runtime: config.Runtime{Workers: 16, Queue: 256, Budget: 32 << 20}, Upstreams: map[string]config.Upstream{"primary": {Endpoints: []string{"http://primary:8080"}}, "shadow": {Endpoints: []string{"http://shadow:8080"}}}}
	if s.Profile {
		c.Admin.BlockProfileRate = 1
		c.Admin.MutexProfileFraction = 1
	}
	if s.Protocol == "h2" {
		c.Server.CertFile = "/bench/server.pem"
		c.Server.KeyFile = "/bench/server.key"
	}
	for i := 0; i < s.Routes; i++ {
		typ := "exact"
		if i%10 >= 6 {
			typ = "prefix"
		}
		if i%10 == 9 {
			typ = "regex"
		}
		path := fmt.Sprintf("/bench/%s/%d", typ, i)
		if typ == "regex" {
			path += "/[0-9]+"
		}
		m := config.Match{Host: "bench.test", Path: config.Predicate{Type: typ, Value: path}}
		if i%5 == 0 {
			m.Headers = []config.Predicate{{Name: "X-Bench", Type: "exact", Value: "yes"}}
		}
		if i%7 == 0 {
			m.Query = []config.Predicate{{Name: "v", Type: "exact", Value: "1"}}
		}
		if i%11 == 0 {
			m.Cookies = []config.Predicate{{Name: "bench", Type: "exact", Value: "canary"}}
		}
		c.Routes = append(c.Routes, config.Route{ID: fmt.Sprintf("r%04d", i), Upstream: "primary", Match: m, Mirror: config.Mirror{Enabled: s.Ratio > 0, Upstream: "shadow", Ratio: s.Ratio, Timeout: config.Duration(500 * time.Millisecond), MaxBody: 65536, Methods: []string{"GET", "HEAD", "POST"}, Headers: []string{"Content-Type"}}})
	}
	return c
}
func (r *runner) proxy(s scenario) error {
	r.remove(r.id + "-proxy")
	b, err := json.MarshalIndent(configuration(s), "", "  ")
	if err != nil {
		return err
	}
	if _, err = config.Parse(b); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(r.work, "config.json"), b, 0644); err != nil {
		return err
	}
	r.save(filepath.Join(s.ID, "config.json"), configuration(s))
	_, err = r.exec(time.Minute, "docker", "run", "-d", "--name", r.id+"-proxy", "--label", "proxylight.bench="+r.id, "--network", r.network, "--network-alias", "proxy", "--cpuset-cpus", r.cpus("0-1"), "--cpus", "2", "--memory", "512m", "--publish", "127.0.0.1::9090", "-v", r.work+":/bench:ro", "-e", "PROXYLIGHT_ADMIN_TOKEN", "-e", "GOMAXPROCS=2", "-e", "GOMEMLIMIT=384MiB", r.imageRef, "-config", "/bench/config.json")
	if err != nil {
		return err
	}
	address, err := r.exec(time.Minute, "docker", "port", r.id+"-proxy", "9090/tcp")
	if err != nil {
		return err
	}
	r.admin = "http://" + strings.TrimSpace(address)
	return r.wait(30*time.Second, func() error { _, err := r.get("/readyz", false); return err })
}
func (r *runner) get(path string, auth bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(r.ctx, "GET", r.admin+path, nil)
	if err != nil {
		return nil, err
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	client := &http.Client{Timeout: 70 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err == nil && resp.StatusCode != 200 {
		err = fmt.Errorf("admin %s HTTP %d", path, resp.StatusCode)
	}
	return b, err
}
func (r *runner) metrics() (map[string]float64, error) {
	b, err := r.get("/metrics", false)
	if err != nil {
		return nil, err
	}
	return benchdata.Parse(string(b)), nil
}
func (r *runner) wait(timeout time.Duration, f func() error) error {
	end := time.Now().Add(timeout)
	for {
		err := f()
		if err == nil {
			return nil
		}
		if time.Now().After(end) {
			return err
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
func (r *runner) drain() error {
	return r.wait(10*time.Second, func() error {
		m, err := r.metrics()
		if err != nil {
			return err
		}
		if benchdata.Pending(m) > 0.5 || m["proxylight_mirror_buffer_bytes"] != 0 || m["proxylight_mirror_queue_depth"] != 0 {
			return fmt.Errorf("mirror pending=%g queue=%g buffer=%g", benchdata.Pending(m), m["proxylight_mirror_queue_depth"], m["proxylight_mirror_buffer_bytes"])
		}
		return nil
	})
}
func number(text string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(text), "%"), 64)
	return v
}

func (r *runner) cpus(wanted string) string {
	if r.cpuCount >= 8 {
		return wanted
	}
	if strings.Contains(wanted, "-") && r.cpuCount >= 2 {
		return "0-1"
	}
	return "0"
}
