package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAcceptancePlan(t *testing.T) {
	for _, changed := range []bool{false, true} {
		plan := acceptancePlan(changed)
		want := 22
		if changed {
			want = 38
		}
		if len(plan) != want {
			t.Fatalf("cases=%d want %d", len(plan), want)
		}
		seen := map[string]bool{}
		for _, s := range plan {
			if seen[s.ID] {
				t.Fatalf("duplicate %s", s.ID)
			}
			seen[s.ID] = true
			if s.Group == "core" && (s.Warm != time.Minute || s.Measure != 5*time.Minute) {
				t.Fatal(s)
			}
		}
		if plan[0].Measure != 10*time.Minute || plan[len(plan)-1].Measure != time.Hour {
			t.Fatal("durations")
		}
		if plan[1].Ratio != 0 || plan[2].Ratio != .1 || plan[3].Ratio != .1 || plan[4].Ratio != 0 {
			t.Fatal("pair order")
		}
	}
}
func TestAcceptanceManifestResume(t *testing.T) {
	r := &runner{suite: "acceptance", manifest: map[string]any{"suite": "acceptance"}}
	if err := r.acceptanceManifest(false); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(r.manifest)
	json.Unmarshal(data, &r.manifest)
	if err := r.acceptanceManifest(true); err != nil {
		t.Fatal(err)
	}
	r.applicationChanged = true
	if r.acceptanceManifest(true) == nil {
		t.Fatal("changed plan accepted")
	}
}
func TestGeneratorResources(t *testing.T) {
	for _, suite := range []string{"smoke", "full", "profile", "acceptance"} {
		r := &runner{suite: suite}
		quota := 2
		set := "2-3"
		if suite == "acceptance" {
			quota = 3
			set = "2,3,7"
		}
		if r.generatorQuota() != quota || r.generatorCPUSet() != set {
			t.Fatal(suite)
		}
	}
}
