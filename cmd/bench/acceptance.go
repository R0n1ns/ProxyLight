package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

func (r *runner) generatorQuota() int {
	if r.suite == "acceptance" {
		return 3
	}
	return 2
}
func (r *runner) generatorCPUSet() string {
	if r.suite == "acceptance" {
		return "2,3,7"
	}
	return "2-3"
}

// A zero RPS in the immutable plan means 50% of this run's calibration.
func acceptancePlan(changed bool) []scenario {
	pre := standard("preflight", "preflight", "h1", 0, .1)
	pre.Measure = 10 * time.Minute
	cases := []scenario{pre}
	protocols := []string{"h1"}
	if changed {
		protocols = append(protocols, "h2")
	}
	for _, p := range protocols {
		count := 10
		if p == "h2" {
			count = 5
		}
		for pair := 1; pair <= count; pair++ {
			ratios := []float64{0, .1}
			if pair%2 == 0 {
				ratios = []float64{.1, 0}
			}
			for _, ratio := range ratios {
				s := standard(fmt.Sprintf("core-%s-%d-%03d", p, pair, int(ratio*100)), "core", p, 0, ratio)
				s.Pair, s.Repeat = pair, pair
				cases = append(cases, s)
			}
		}
	}
	if changed {
		for _, mode := range []string{"normal", "slow", "timeout", "500", "unavailable"} {
			s := standard("fault-"+mode, "fault", "h1", 0, 1)
			s.Shadow, s.Warm, s.Measure = mode, 30*time.Second, 3*time.Minute
			cases = append(cases, s)
		}
		s := standard("reload", "reload", "h1", 0, .1)
		s.Reload = true
		s.Measure = 10 * time.Minute
		cases = append(cases, s)
	}
	s := standard("soak", "soak", "h1", 0, .1)
	s.Soak = true
	s.Measure = time.Hour
	return append(cases, s)
}

func (r *runner) acceptanceManifest(resume bool) error {
	if resume && r.manifest["suite"] != r.suite {
		return fmt.Errorf("resume suite differs")
	}
	if r.suite != "acceptance" {
		return nil
	}
	pairs := map[string]int{"h1": 10}
	if r.applicationChanged {
		pairs["h2"] = 5
	}
	fields := map[string]any{"expected_pairs": pairs, "planned_scenarios": acceptancePlan(r.applicationChanged), "generator_cpu_quota": r.generatorQuota(), "generator_cpuset": r.generatorCPUSet(), "application_changed": r.applicationChanged, "calibration_policy": "100..20000 doubling then bisection to 10%; h1 before preflight; h2 before h2 pairs; planned RPS=0 resolves to capacity/2"}
	for key, value := range fields {
		if resume {
			next, _ := json.Marshal(value)
			var canonical any
			if err := json.Unmarshal(next, &canonical); err != nil {
				return err
			}
			if !reflect.DeepEqual(r.manifest[key], canonical) {
				return fmt.Errorf("resume plan differs: %s", key)
			}
		}
		r.manifest[key] = value
	}
	if limits, ok := r.manifest["limits"].(map[string]any); ok {
		limits["generator"] = "CPU 2,3,7, 3 CPU, 3GiB"
	}
	return nil
}

func (r *runner) acceptanceSuite() error {
	if _, err := r.calibrate("h1"); err != nil {
		return err
	}
	var failures []error
	for _, s := range acceptancePlan(r.applicationChanged) {
		if r.ctx.Err() != nil {
			return errors.Join(append(failures, r.ctx.Err())...)
		}
		if _, err := r.calibrate(s.Protocol); err != nil {
			return errors.Join(append(failures, err)...)
		}
		s.RPS = r.capacity[s.Protocol] / 2
		res, err := r.perform(s)
		if s.Group == "preflight" {

			if err == nil {
				_, err = r.exec(10*time.Minute, "python", "bench/analyze.py", r.dir)
				if err == nil {
					var analysis struct {
						Invalid []string `json:"invalid_cases"`
					}
					data, readErr := os.ReadFile(filepath.Join(r.dir, "analysis.json"))
					err = readErr
					if err == nil {
						err = json.Unmarshal(data, &analysis)
					}
					for _, id := range analysis.Invalid {
						if id == s.ID {
							res.Valid = false
							res.InvalidReasons = append(res.InvalidReasons, "raw verification failed")
						}
					}
				}
			}
			if err != nil || !res.Valid || res.ErrorRate > .001 || res.MirrorDrop == nil || *res.MirrorDrop >= .01 || res.MirrorSuccess == nil || *res.MirrorSuccess < .99 {
				e := fmt.Errorf("preflight rejected: %v; %v", err, res.InvalidReasons)
				if saveErr := r.save("preflight-rejection.json", map[string]any{"error": e.Error(), "result": res}); saveErr != nil {
					return errors.Join(e, saveErr)
				}
				return e
			}
		} else if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", s.ID, err))
		}
	}
	return errors.Join(failures...)
}
