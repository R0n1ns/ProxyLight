package benchdata

import "testing"

func TestMirrorAccountingAndNonfiniteSamples(t *testing.T) {
	m := Parse("proxylight_mirror_events_total{event=\"selected\",reason=\"\"} 10\nproxylight_mirror_events_total{event=\"completed\",reason=\"success\"} 5\nproxylight_mirror_events_total{event=\"error\",reason=\"timeout\"} 2\nproxylight_mirror_events_total{event=\"dropped\",reason=\"queue_full\"} 2\nprocess_resident_memory_bytes NaN\n")
	if Pending(m) != 1 || m["mirror.completed.success"] != 5 || m["mirror.dropped.queue_full"] != 2 {
		t.Fatalf("incorrect lifecycle accounting: %v", m)
	}
	if _, ok := m["process_resident_memory_bytes"]; ok {
		t.Fatal("nonfinite sample admitted")
	}
	if Delta(map[string]float64{"mirror.selected": 2}, m, "mirror.selected") != 8 {
		t.Fatal("counter delta")
	}
}
