// Package benchdata reads the bounded metrics needed by the experiment runner.
package benchdata

import (
	"math"
	"strconv"
	"strings"
)

func Parse(text string) map[string]float64 {
	out := map[string]float64{}
	for _, line := range strings.Split(text, "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		value, err := strconv.ParseFloat(f[1], 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		name := strings.SplitN(f[0], "{", 2)[0]
		switch name {
		case "process_cpu_seconds_total", "process_resident_memory_bytes", "go_memstats_heap_alloc_bytes", "go_memstats_heap_inuse_bytes", "go_memstats_gc_cpu_fraction", "go_goroutines", "proxylight_mirror_queue_depth", "proxylight_mirror_buffer_bytes", "proxylight_mirror_body_bytes_total":
			out[name] += value
		case "proxylight_requests_total":
			out[name] += value
		case "proxylight_config_reload_total":
			out[name+"."+label(f[0], "outcome")] += value
		case "proxylight_mirror_events_total":
			out["mirror."+label(f[0], "event")] += value
			out["mirror."+label(f[0], "event")+"."+label(f[0], "reason")] += value
		}
	}
	return out
}
func label(s, key string) string {
	marker := key + `="`
	i := strings.Index(s, marker)
	if i < 0 {
		return ""
	}
	rest := s[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}
func Delta(before, after map[string]float64, key string) float64 { return after[key] - before[key] }
func Pending(m map[string]float64) float64 {
	return m["mirror.selected"] - m["mirror.completed"] - m["mirror.error"] - m["mirror.dropped"]
}
