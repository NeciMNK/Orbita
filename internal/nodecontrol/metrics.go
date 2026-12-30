package nodecontrol

// This file measures the CPU and memory load of the local machine.

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// minSampleInterval is the shortest period over which CPU usage is averaged.
// Several topology viewers share one sampler and would otherwise shrink the
// period until the result is noise.
const minSampleInterval = time.Second

// Load is the utilization of a machine in percent.
type Load struct {
	CPUPercent float64
	RAMPercent float64
}

// Score condenses the load to 0 (idle) .. 1 (saturated). Memory alone barely
// raises it, because an idle server already uses some, but a busy CPU does.
func (l Load) Score() float64 {
	return clamp(max(l.CPUPercent, 0.7*l.CPUPercent+0.3*l.RAMPercent)/100, 1)
}

// clamp limits v to 0..limit and maps NaN to 0.
func clamp(v, limit float64) float64 {
	if !(v > 0) {
		return 0
	}
	return min(v, limit)
}

// LoadSampler reads the load from Linux's /proc. On other systems, which are used
// for development only, it reports zero. It is safe for concurrent use.
type LoadSampler struct {
	mu         sync.Mutex // guards all fields below
	last       Load
	sampledAt  time.Time
	busy, full uint64 // counters of the previous sample
}

// Sample returns the load since the previous call. The first call covers the
// time since boot.
func (s *LoadSampler) Sample() Load {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sampledAt.IsZero() && time.Since(s.sampledAt) < minSampleInterval {
		return s.last
	}
	s.sampledAt = time.Now()

	if data, err := os.ReadFile("/proc/stat"); err == nil {
		if busy, full, ok := parseCPU(string(data)); ok {
			// iowait may decrease, so guard against an underflow.
			if full > s.full && busy >= s.busy {
				s.last.CPUPercent = clamp(100*float64(busy-s.busy)/float64(full-s.full), 100)
			}
			s.busy, s.full = busy, full
		}
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		s.last.RAMPercent = parseMemory(string(data))
	}
	return s.last
}

// parseCPU reads the summary line "cpu user nice system idle iowait irq softirq
// steal guest guest_nice" of /proc/stat.
func parseCPU(stat string) (busy, full uint64, ok bool) {
	line, _, _ := strings.Cut(stat, "\n")
	fields := strings.Fields(line)
	if len(fields) < 6 || fields[0] != "cpu" {
		return 0, 0, false
	}
	// Guest time (after the 8th value) is already included in user and nice.
	for i, field := range fields[1:min(len(fields), 9)] {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		full += value
		if i != 3 && i != 4 { // idle and iowait
			busy += value
		}
	}
	return busy, full, true
}

// parseMemory returns the used percentage. It relies on MemAvailable, because
// MemFree counts reclaimable caches as used.
func parseMemory(meminfo string) float64 {
	values := make(map[string]float64)
	for line := range strings.Lines(meminfo) {
		if fields := strings.Fields(line); len(fields) >= 2 {
			values[fields[0]], _ = strconv.ParseFloat(fields[1], 64)
		}
	}
	total := values["MemTotal:"]
	if total == 0 {
		return 0
	}
	return clamp(100*(1-values["MemAvailable:"]/total), 100)
}
