package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"proxylight/internal/benchdata"
)

type k6Summary struct {
	Metrics map[string]struct {
		Values map[string]float64 `json:"values"`
	} `json:"metrics"`
}

func (r *runner) k6(s scenario, stage string, duration time.Duration, raw bool) error {
	r.phase(s.ID, stage)
	dir := "/results/" + s.ID + "/" + stage
	if _, err := r.exec(time.Minute, "docker", "exec", r.loader, "mkdir", "-p", dir); err != nil {
		return err
	}
	url := "http://proxy:8080"
	if s.Protocol == "h2" {
		url = "https://proxy:8080"
	}
	args := []string{"exec", "-e", "K6_NO_USAGE_REPORT=true", "-e", "SSL_CERT_FILE=/bench/ca.pem", "-e", fmt.Sprintf("RPS=%d", s.RPS), "-e", fmt.Sprintf("ROUTES=%d", s.Routes), "-e", fmt.Sprintf("BODY_BYTES=%d", s.Body), "-e", "URL=" + url, "-e", "PROTOCOL=" + s.Protocol, "-e", "DURATION=" + duration.String(), "-e", "OUT=" + dir, r.loader, "k6", "run", "--quiet"}
	if raw {
		args = append(args, "--out", "json="+dir+"/raw.json.gz")
	}
	args = append(args, "/scripts/scenario.js")
	_, err := r.exec(duration+3*time.Minute, "docker", args...)
	return err
}
func (r *runner) perform(s scenario) (result, error) {
	if s.Shadow == "" {
		s.Shadow = "normal"
	}
	if s.Matcher == "" {
		s.Matcher = "indexed"
	}
	var existing result
	path := filepath.Join(r.dir, s.ID, "result.json")
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &existing) == nil {
		a, _ := json.Marshal(existing.Scenario)
		b, _ := json.Marshal(s)
		if string(a) != string(b) {
			return existing, fmt.Errorf("checkpoint scenario changed: %s", s.ID)
		}
		r.results = append(r.results, existing)
		fmt.Printf("SKIP checkpoint %s valid=%v\n", s.ID, existing.Valid)
		return existing, nil
	}
	res := result{Scenario: s, Valid: true, DurationSeconds: s.Measure.Seconds()}
	r.phase(s.ID, "prepare")
	fmt.Printf("START %s protocol=%s mode=%s ratio=%.2f RPS=%d warm=%s measure=%s\n", s.ID, s.Protocol, s.Matcher, s.Ratio, s.RPS, s.Warm, s.Measure)
	if err := r.backend("shadow", s.Shadow); err != nil {
		return res, err
	}
	if err := r.proxy(s); err != nil {
		return res, err
	}
	if err := r.k6(s, "warmup", s.Warm, false); err != nil {
		return res, err
	}
	if err := r.drain(); err != nil {
		return res, err
	}
	if s.Soak {
		fmt.Println("SOAK normalized pre-load baseline: 3m idle and GC")
		if err := r.pause(3 * time.Minute); err != nil {
			return res, err
		}
		if err := r.heap(s.ID, "heap-before.pprof"); err != nil {
			return res, err
		}
		res.SoakBefore, _ = r.metrics()
	}
	var err error
	res.Before, err = r.metrics()
	if err != nil {
		return res, err
	}
	if _, err = r.exec(time.Minute, "docker", "exec", r.loader, "mkdir", "-p", "/results/"+s.ID); err != nil {
		return res, err
	}
	r.remove(r.id + "-observe")
	_, err = r.exec(time.Minute, "docker", "run", "-d", "--name", r.id+"-observe", "--label", "proxylight.bench="+r.id, "--network", r.network, "--cpuset-cpus", r.cpus("6"), "--cpus", "1", "--memory", "128m", "--user", "0", "-v", r.volume+":/results", "--entrypoint", "/usr/local/bin/bench-observe", r.imageRef, "-url", "http://proxy:9090/metrics", "-out", "/results/"+s.ID+"/telemetry.jsonl")
	if err != nil {
		return res, err
	}
	monitorCtx, stop := context.WithCancel(r.ctx)
	var wg sync.WaitGroup
	var cpuMu sync.Mutex
	var generatorRows []map[string]any
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-monitorCtx.Done():
				return
			case <-ticker.C:
				out, e := r.exec(15*time.Second, "docker", "stats", "--no-stream", "--format", "{{.CPUPerc}}", r.loader)
				row := map[string]any{"time": time.Now().UTC(), "cpu_percent": number(out)}
				if e != nil {
					row["error"] = e.Error()
				}
				cpuMu.Lock()
				generatorRows = append(generatorRows, row)
				if number(out) > res.MaxGeneratorCPU {
					res.MaxGeneratorCPU = number(out)
				}
				cpuMu.Unlock()
			}
		}
	}()
	var reloadRows []map[string]any
	var reloadMu sync.Mutex
	if s.Reload {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			i := 0
			for {
				select {
				case <-monitorCtx.Done():
					return
				case <-ticker.C:
					i++
					var data []byte
					kind := "valid"
					if i%2 == 0 {
						data = []byte(`{"version":1,"invalid_benchmark_field":true}`)
						kind = "invalid"
					} else {
						candidate := s
						if i%4 == 1 {
							candidate.Ratio = .2
						}
						data, _ = json.Marshal(configuration(candidate))
					}
					e := r.writeConfig(data)
					reloadMu.Lock()
					reloadRows = append(reloadRows, map[string]any{"time": time.Now().UTC(), "kind": kind, "error": fmt.Sprint(e)})
					reloadMu.Unlock()
				}
			}
		}()
	}
	profileErr := make(chan error, 1)
	if s.Profile {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := r.pause(10 * time.Second); e != nil {
				profileErr <- e
				return
			}
			for _, item := range []struct{ path, name string }{{"/debug/pprof/profile?seconds=30", "cpu.pprof"}, {"/debug/pprof/heap?gc=1", "heap.pprof"}, {"/debug/pprof/block", "block.pprof"}, {"/debug/pprof/mutex", "mutex.pprof"}} {
				b, e := r.get(item.path, true)
				if e == nil {
					e = os.WriteFile(filepath.Join(r.dir, s.ID, item.name), b, 0600)
				}
				if e != nil {
					profileErr <- e
					return
				}
			}
			profileErr <- nil
		}()
	}
	loadErr := r.k6(s, "measure", s.Measure, true)
	stop()
	wg.Wait()
	r.save(filepath.Join(s.ID, "generator.json"), generatorRows)
	if s.Reload {
		r.save(filepath.Join(s.ID, "reload-events.json"), reloadRows)
		data, _ := json.Marshal(configuration(s))
		r.writeConfig(data)
	}
	if s.Profile {
		if err = <-profileErr; err != nil {
			res.InvalidReasons = append(res.InvalidReasons, "profiling: "+err.Error())
			res.Valid = false
		}
	}
	drainErr := r.drain()
	res.DrainComplete = drainErr == nil
	res.After, err = r.metrics()
	if err != nil {
		return res, err
	}
	if s.Soak {
		fmt.Println("SOAK post-load normalization: 3m idle and GC")
		if err = r.pause(3 * time.Minute); err != nil {
			return res, err
		}
		if err = r.heap(s.ID, "heap-after.pprof"); err != nil {
			return res, err
		}
		res.SoakAfter, _ = r.metrics()
	}
	if _, err = r.exec(time.Minute, "docker", "stop", "--timeout", "5", r.id+"-observe"); err != nil {
		return res, err
	}
	if _, err = r.exec(3*time.Minute, "docker", "cp", r.loader+":/results/"+s.ID+"/.", filepath.Join(r.dir, s.ID)); err != nil {
		return res, err
	}
	if loadErr != nil {
		return res, loadErr
	}
	var summary k6Summary
	data, err := os.ReadFile(filepath.Join(r.dir, s.ID, "measure", "summary.json"))
	if err != nil {
		return res, err
	}
	if err = json.Unmarshal(data, &summary); err != nil {
		return res, err
	}
	lat := summary.Metrics["http_req_duration"].Values
	res.P50 = lat["p(50)"]
	res.P95 = lat["p(95)"]
	res.P99 = lat["p(99)"]
	requests := summary.Metrics["http_reqs"].Values["count"]
	res.Achieved = requests / s.Measure.Seconds()
	res.ErrorRate = summary.Metrics["bench_errors"].Values["rate"]
	res.DroppedIterations = summary.Metrics["dropped_iterations"].Values["count"]
	invalidate := func(reason string) { res.Valid = false; res.InvalidReasons = append(res.InvalidReasons, reason) }
	if requests == 0 {
		invalidate("no measured requests")
	}
	if res.DroppedIterations > 0 {
		invalidate("generator dropped iterations")
	}
	if res.Achieved < float64(s.RPS)*.99 {
		invalidate("achieved RPS below 99% offered")
	}
	if res.MaxGeneratorCPU >= float64(r.generatorQuota())*80 {
		invalidate("generator CPU >=80% of its CPU quota")
	}
	if !res.DrainComplete {
		invalidate("incomplete mirror accounting: " + fmt.Sprint(drainErr))
	}
	selected := benchdata.Delta(res.Before, res.After, "mirror.selected")
	if selected > 0 {
		drop := benchdata.Delta(res.Before, res.After, "mirror.dropped") / selected
		res.MirrorDrop = &drop
		e := benchdata.Delta(res.Before, res.After, "mirror.error") / selected
		res.MirrorError = &e
		success := benchdata.Delta(res.Before, res.After, "mirror.completed.success") / selected
		res.MirrorSuccess = &success
	}
	if requests > 0 {
		sampled := selected / requests
		res.SamplingFraction = &sampled
		if s.Ratio > 0 && s.Body <= 65536 && !s.Reload {
			tolerance := 5*math.Sqrt(s.Ratio*(1-s.Ratio)/requests) + .001
			if math.Abs(sampled-s.Ratio) > tolerance {
				invalidate("sampling fraction outside declared tolerance")
			}
		}
	}
	if s.Body > 65536 && selected != 0 {
		invalidate("oversized requests selected for mirroring")
	}
	var telemetryRows []map[string]any
	var previousSample time.Time
	text, _ := os.ReadFile(filepath.Join(r.dir, s.ID, "telemetry.jsonl"))
	for _, line := range strings.Split(string(text), "\n") {
		if line == "" {
			continue
		}
		var row struct {
			Time    string
			Metrics map[string]float64
			Error   string
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Error != "" {
			invalidate("observer sample failed")
			continue
		}
		m := row.Metrics
		stamp, e := time.Parse(time.RFC3339Nano, row.Time)
		if e != nil {
			invalidate("invalid observer timestamp")
		} else {
			if !previousSample.IsZero() && (stamp.Sub(previousSample) > 5*time.Second || !stamp.After(previousSample)) {
				invalidate("observer clock discontinuity or host/VM suspension")
			}
			previousSample = stamp
		}
		res.MaxQueue = math.Max(res.MaxQueue, m["proxylight_mirror_queue_depth"])
		res.MaxBuffer = math.Max(res.MaxBuffer, m["proxylight_mirror_buffer_bytes"])
		res.MaxRSS = math.Max(res.MaxRSS, m["process_resident_memory_bytes"])
		telemetryRows = append(telemetryRows, map[string]any{"time": row.Time, "metrics": m})
	}
	if len(telemetryRows) == 0 {
		invalidate("no observer samples")
	}
	if res.MaxQueue > 256 || res.MaxBuffer > 32<<20 || res.MaxRSS > 512<<20 {
		invalidate("declared resource bound exceeded")
	}
	if s.Reload && (benchdata.Delta(res.Before, res.After, "proxylight_config_reload_total.success") < 1 || benchdata.Delta(res.Before, res.After, "proxylight_config_reload_total.error") < 1) {
		invalidate("reload outcomes not both observed")
	}
	if s.Soak {
		if res.SoakAfter["go_goroutines"] > res.SoakBefore["go_goroutines"]+8 {
			invalidate("post-soak goroutine growth")
		}
		if res.SoakAfter["go_memstats_heap_alloc_bytes"] > res.SoakBefore["go_memstats_heap_alloc_bytes"]*1.2+8<<20 {
			invalidate("post-soak retained heap growth")
		}
	}
	if err = r.save(filepath.Join(s.ID, "result.json"), res); err != nil {
		return res, err
	}
	r.results = append(r.results, res)
	r.mu.Lock()
	r.completedCases++
	r.mu.Unlock()
	r.save("results.json", r.results)
	// Raw data has been copied to the host; bound usage of the temporary Docker volume.
	r.exec(time.Minute, "docker", "exec", r.loader, "rm", "-rf", "/results/"+s.ID)
	r.exec(time.Minute, "docker", "logs", "--tail", "100", r.id+"-proxy")
	if s.Profile {
		for _, name := range []string{"cpu", "heap", "block", "mutex"} {
			r.exec(time.Minute, "go", "tool", "pprof", "-top", "-nodecount=25", filepath.Join(r.dir, s.ID, name+".pprof"))
		}
	}
	fmt.Printf("DONE %s valid=%v p99=%.3fms errors=%.5f achieved=%.1f selected=%.0f\n", s.ID, res.Valid, res.P99, res.ErrorRate, res.Achieved, selected)
	var total int64
	filepath.WalkDir(r.dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			info, e := d.Info()
			if e == nil {
				total += info.Size()
			}
		}
		return nil
	})
	if total > 20<<30 {
		return res, fmt.Errorf("artifact budget of 20GiB exhausted; completed results retained")
	}
	return res, nil
}
func (r *runner) writeConfig(data []byte) error {
	path := filepath.Join(r.work, "config.json")
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0644); err != nil {
		return err
	}
	return os.Rename(temp, path)
}
func (r *runner) pause(d time.Duration) error {
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-time.After(d):
		return nil
	}
}
func (r *runner) heap(id, name string) error {
	data, err := r.get("/debug/pprof/heap?gc=1", true)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.dir, id, name), data, 0600)
}
func standard(id, group, protocol string, rps int, ratio float64) scenario {
	return scenario{ID: id, Group: group, Protocol: protocol, Matcher: "indexed", Shadow: "normal", Routes: 100, RPS: rps, Ratio: ratio, Body: -1, Warm: time.Minute, Measure: 5 * time.Minute}
}
func (r *runner) smoke() error {
	for _, protocol := range []string{"h1", "h2"} {
		for _, matcher := range []string{"indexed", "linear"} {
			s := standard("smoke-"+protocol+"-"+matcher, "smoke", protocol, 100, .1)
			s.Matcher = matcher
			s.Warm = 2 * time.Second
			s.Measure = 10 * time.Second
			res, err := r.perform(s)
			if err != nil {
				return err
			}
			if !res.Valid || res.ErrorRate != 0 || res.MirrorSuccess == nil || *res.MirrorSuccess < .99 {
				return fmt.Errorf("smoke failed: %+v", res)
			}
		}
	}
	s := standard("smoke-profile", "profile", "h1", 100, .1)
	s.Profile = true
	s.Warm = 2 * time.Second
	s.Measure = 50 * time.Second
	res, err := r.perform(s)
	if err != nil {
		return err
	}
	if !res.Valid {
		return fmt.Errorf("profile smoke invalid: %v", res.InvalidReasons)
	}
	return nil
}
func (r *runner) calibrate(protocol string) (int, error) {
	if rate := r.capacity[protocol]; rate > 0 {
		return rate, nil
	}
	low, high := 0, 0
	validUpper := false
	for rate := 100; rate <= 20000; rate *= 2 {
		s := standard(fmt.Sprintf("cal-%s-%05d", protocol, rate), "calibration", protocol, rate, 0)
		s.Warm = 30 * time.Second
		s.Measure = time.Minute
		res, err := r.perform(s)
		if err != nil {
			return 0, err
		}
		if !res.Valid || res.P99 > 50 || res.ErrorRate > .001 {
			high = rate
			validUpper = res.Valid
			break
		}
		low = rate
	}
	if low == 0 {
		return 0, fmt.Errorf("baseline SLO not met at minimum 100 RPS")
	}
	if high == 0 {
		return 0, fmt.Errorf("baseline capacity exceeds search ceiling; increase declared calibration ceiling before acceptance")
	}
	for float64(high-low)/float64(low) > .1 {
		rate := (low + high) / 2
		s := standard(fmt.Sprintf("cal-%s-%05d", protocol, rate), "calibration", protocol, rate, 0)
		s.Warm = 30 * time.Second
		s.Measure = time.Minute
		res, err := r.perform(s)
		if err != nil {
			return 0, err
		}
		if res.Valid && res.P99 <= 50 && res.ErrorRate <= .001 {
			low = rate
		} else {
			high = rate
			validUpper = res.Valid
		}
	}
	if !validUpper {
		return 0, fmt.Errorf("%s capacity inconclusive: generator/observer limit before a valid proxy SLO failure; valid lower bound %d RPS", protocol, low)
	}
	r.capacity[protocol] = low
	r.save("capacity.json", r.capacity)
	return low, nil
}
func (r *runner) full() error {
	for _, p := range []string{"h1", "h2"} {
		if _, err := r.calibrate(p); err != nil {
			return err
		}
	}
	for _, p := range []string{"h1", "h2"} {
		rate := r.capacity[p] / 2
		for repeat := 1; repeat <= 5; repeat++ {
			ratios := []float64{0, .1}
			if repeat%2 == 0 {
				ratios = []float64{.1, 0}
			}
			for _, ratio := range ratios {
				s := standard(fmt.Sprintf("core-%s-%d-%03d", p, repeat, int(ratio*100)), "core", p, rate, ratio)
				s.Pair = repeat
				s.Repeat = repeat
				if _, err := r.perform(s); err != nil {
					return err
				}
			}
		}
	}
	rate := r.capacity["h1"] / 2
	for rep := 1; rep <= 3; rep++ {
		var cases []scenario
		for _, ratio := range []float64{0, .01, .1, .5, 1} {
			s := standard(fmt.Sprintf("ratio-%d-%03d", rep, int(ratio*100)), "ratio", "h1", rate, ratio)
			cases = append(cases, s)
		}
		for _, body := range []int{0, 1024, 16384, 65536, 131072} {
			for _, ratio := range []float64{0, .1} {
				s := standard(fmt.Sprintf("body-%d-%d-%03d", rep, body, int(ratio*100)), "body", "h1", rate, ratio)
				s.Body = body
				cases = append(cases, s)
			}
		}
		for _, load := range []int{25, 50, 75, 90} {
			for _, ratio := range []float64{0, .1} {
				s := standard(fmt.Sprintf("load-%d-%d-%03d", rep, load, int(ratio*100)), "load", "h1", r.capacity["h1"]*load/100, ratio)
				cases = append(cases, s)
			}
		}
		for _, routes := range []int{10, 100, 1000} {
			for _, matcher := range []string{"indexed", "linear"} {
				s := standard(fmt.Sprintf("router-%d-%d-%s", rep, routes, matcher), "router", "h1", rate, 0)
				s.Matcher = matcher
				s.Routes = routes
				cases = append(cases, s)
			}
		}
		if rep%2 == 0 {
			for i, j := 0, len(cases)-1; i < j; i, j = i+1, j-1 {
				cases[i], cases[j] = cases[j], cases[i]
			}
		}
		for _, s := range cases {
			s.Pair = rep
			s.Repeat = rep
			s.Warm = 30 * time.Second
			s.Measure = 90 * time.Second
			if _, err := r.perform(s); err != nil {
				return err
			}
		}
	}
	for _, mode := range []string{"normal", "slow", "timeout", "500", "unavailable"} {
		s := standard("fault-"+mode, "fault", "h1", r.capacity["h1"]*9/10, 1)
		s.Shadow = mode
		s.Warm = 30 * time.Second
		s.Measure = 3 * time.Minute
		if _, err := r.perform(s); err != nil {
			return err
		}
	}
	s := standard("reload", "reload", "h1", rate, .1)
	s.Reload = true
	s.Measure = 10 * time.Minute
	if _, err := r.perform(s); err != nil {
		return err
	}
	s = standard("soak", "soak", "h1", rate, .1)
	s.Soak = true
	s.Measure = time.Hour
	if _, err := r.perform(s); err != nil {
		return err
	}
	if err := r.profileSuite(); err != nil {
		return err
	}
	return r.microSuite()
}

func (r *runner) microSuite() error {
	r.phase("microbenchmarks", "run")
	fmt.Println("Microbenchmarks on reserved CPU 7, outside acceptance measurements")
	if _, err := r.exec(12*time.Minute, "docker", "build", "--target", "build", "-t", "proxylight:bench-tools", "."); err != nil {
		return err
	}
	out, err := r.exec(10*time.Minute, "docker", "run", "--rm", "--cpuset-cpus", "7", "--cpus", "1", "--memory", "1g", "-e", "GOMAXPROCS=1", "-e", "GOMEMLIMIT=768MiB", "--entrypoint", "go", "proxylight:bench-tools", "test", "-run", "^$", "-bench", "Benchmark(RouterMixed|Capture)$", "-benchmem", "-count=5", "-benchtime=2s", "./internal/router", "./internal/mirror")
	if e := os.WriteFile(filepath.Join(r.dir, "microbenchmarks.txt"), []byte(out), 0600); e != nil {
		return e
	}
	return err
}
func (r *runner) profileSuite() error {
	rate := 100
	if r.capacity["h1"] > 0 {
		rate = r.capacity["h1"] / 2
	}
	for _, ratio := range []float64{0, .1, 1} {
		s := standard(fmt.Sprintf("profile-%03d", int(ratio*100)), "profile", "h1", rate, ratio)
		s.Profile = true
		s.Warm = 30 * time.Second
		s.Measure = time.Minute
		if _, err := r.perform(s); err != nil {
			return err
		}
	}
	return nil
}
