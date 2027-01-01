// Package sysmetrics records the load of the machine that the panel runs on.
//
// Data flow: Collector.Run reads the kernel counters every few seconds from the start of the
// panel on, turns them into a Sample and keeps the latest ones in a ring buffer. Snapshot
// returns the current values, the averages and peaks of the recorded period and its history,
// which GET /api/v1/system/metrics passes on. Charts are therefore complete whenever an admin
// opens the dashboard.
//
// Boundaries: the history lives in memory and starts anew with the panel. The values come from
// procfs (proc(5)) and statfs(2). Where those do not exist, such as on Windows, the host values
// are nil: a zero would look like an idle machine.
package sysmetrics

import (
	"context"
	"math"
	"runtime"
	"sync"
	"time"
)

const (
	// DefaultInterval is the time between two samples.
	DefaultInterval = 5 * time.Second
	// DefaultCapacity is the length of the history: 15 minutes at the default interval.
	DefaultCapacity = 180
)

// Sample is the MetricSample schema of api/openapi.yaml: the load at one point in time. Shares
// are in percent; rates are in bits per second, averaged since the previous sample.
type Sample struct {
	Timestamp  time.Time `json:"timestamp"`
	CPUPct     *float64  `json:"cpu_pct"`
	MemPct     *float64  `json:"mem_pct"`
	SwapPct    *float64  `json:"swap_pct"`
	DiskPct    *float64  `json:"disk_pct"`
	NetTxBps   *float64  `json:"net_tx_bps"`
	NetRxBps   *float64  `json:"net_rx_bps"`
	TCPSockets *int      `json:"tcp_sockets"`
	UDPSockets *int      `json:"udp_sockets"`
}

// Snapshot is the part of the SystemMetrics schema of api/openapi.yaml that describes the
// machine. Averages and peaks cover the samples in History.
type Snapshot struct {
	HostCPUPct *float64 `json:"host_cpu_pct"`
	HostLoad1  *float64 `json:"host_load1"`
	VCPUCount  int      `json:"vcpu_count"`
	CPUAvgPct  *float64 `json:"cpu_avg_pct"`
	CPUPeakPct *float64 `json:"cpu_peak_pct"`

	HostMemUsedPct    *float64 `json:"host_mem_used_pct"`
	HostMemUsedBytes  *uint64  `json:"host_mem_used_bytes"`
	HostMemTotalBytes *uint64  `json:"host_mem_total_bytes"`
	MemAvgPct         *float64 `json:"mem_avg_pct"`
	MemPeakPct        *float64 `json:"mem_peak_pct"`

	SwapUsedPct    *float64 `json:"swap_used_pct"`
	SwapUsedBytes  *uint64  `json:"swap_used_bytes"`
	SwapTotalBytes *uint64  `json:"swap_total_bytes"`
	SwapAvgPct     *float64 `json:"swap_avg_pct"`
	SwapPeakPct    *float64 `json:"swap_peak_pct"`

	DiskUsedPct    *float64 `json:"disk_used_pct"`
	DiskUsedBytes  *uint64  `json:"disk_used_bytes"`
	DiskTotalBytes *uint64  `json:"disk_total_bytes"`
	DiskFreeBytes  *uint64  `json:"disk_free_bytes"`
	DiskAvgPct     *float64 `json:"disk_avg_pct"`

	NetTxBps        *float64 `json:"net_tx_bps"`
	NetRxBps        *float64 `json:"net_rx_bps"`
	NetTotalTxBytes *uint64  `json:"net_total_tx_bytes"`
	NetTotalRxBytes *uint64  `json:"net_total_rx_bytes"`
	NetAvgTxBps     *float64 `json:"net_avg_tx_bps"`
	NetAvgRxBps     *float64 `json:"net_avg_rx_bps"`
	NetPeakBps      *float64 `json:"net_peak_bps"`

	TCPSockets   *int `json:"tcp_sockets"`
	UDPSockets   *int `json:"udp_sockets"`
	TotalSockets *int `json:"total_sockets"`

	HostUptimeSeconds *int64   `json:"host_uptime_seconds"`
	ServerIPs         []string `json:"server_ips"`

	// HistoryIntervalSeconds and HistoryCapacity give charts their scale while the buffer fills.
	HistoryIntervalSeconds float64  `json:"history_interval_seconds"`
	HistoryCapacity        int      `json:"history_capacity"`
	History                []Sample `json:"history"` // oldest first
}

// Options configures a Collector. The zero value is ready for production.
type Options struct {
	Interval time.Duration // defaults to DefaultInterval
	Capacity int           // defaults to DefaultCapacity

	// source replaces the kernel in tests.
	source func() reading
}

// Collector samples the machine in the background. It is safe for concurrent use.
type Collector struct {
	opts Options

	mu      sync.RWMutex // guards the fields below
	history ring
	last    reading
	lastAt  time.Time
}

// New returns a collector that has taken its first sample, so that a Snapshot is never empty.
// The caller runs its loop.
func New(opts Options) *Collector {
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval
	}
	if opts.Capacity <= 0 {
		opts.Capacity = DefaultCapacity
	}
	if opts.source == nil {
		opts.source = host{proc: "/proc"}.read
	}
	c := &Collector{opts: opts, history: ring{items: make([]Sample, opts.Capacity)}}
	c.record(opts.source(), time.Now())
	return c
}

// Run takes a sample in every interval until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	ticker := time.NewTicker(c.opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			// Read before locking: slow kernel files must not delay requests.
			c.record(c.opts.source(), time.Now())
		case <-ctx.Done():
			return
		}
	}
}

// record turns a reading into a sample. The kernel only provides totals since the boot, so the
// first sample has neither a CPU load nor rates.
func (c *Collector) record(r reading, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Sample{
		Timestamp: now.UTC(), MemPct: r.mem.pct(), SwapPct: r.swap.pct(), DiskPct: r.disk.pct(),
		TCPSockets: r.tcp, UDPSockets: r.udp,
	}
	if !c.lastAt.IsZero() {
		s.CPUPct = cpuLoad(c.last.cpu, r.cpu)
		s.NetTxBps, s.NetRxBps = netRates(c.last.net, r.net, now.Sub(c.lastAt))
	}
	c.history.push(s)
	c.last, c.lastAt = r, now
}

// Snapshot returns the latest values with their history. The caller may keep and change it.
func (c *Collector) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	history := c.history.list()
	current, r := history[len(history)-1], c.last // never empty, see New
	out := Snapshot{
		HostCPUPct: current.CPUPct, HostLoad1: r.load1, VCPUCount: runtime.NumCPU(),
		HostMemUsedPct: current.MemPct, SwapUsedPct: current.SwapPct, DiskUsedPct: current.DiskPct,
		NetTxBps: current.NetTxBps, NetRxBps: current.NetRxBps,
		TCPSockets: r.tcp, UDPSockets: r.udp, HostUptimeSeconds: r.uptime,
		ServerIPs:              append([]string{}, r.ips...), // not nil, which JSON would turn into null
		HistoryIntervalSeconds: c.opts.Interval.Seconds(), HistoryCapacity: c.opts.Capacity, History: history,
	}
	out.CPUAvgPct, out.CPUPeakPct = stats(history, func(s Sample) *float64 { return s.CPUPct })
	out.MemAvgPct, out.MemPeakPct = stats(history, func(s Sample) *float64 { return s.MemPct })
	out.SwapAvgPct, out.SwapPeakPct = stats(history, func(s Sample) *float64 { return s.SwapPct })
	out.DiskAvgPct, _ = stats(history, func(s Sample) *float64 { return s.DiskPct })
	var peakTx, peakRx *float64
	out.NetAvgTxBps, peakTx = stats(history, func(s Sample) *float64 { return s.NetTxBps })
	out.NetAvgRxBps, peakRx = stats(history, func(s Sample) *float64 { return s.NetRxBps })
	if peakTx != nil && peakRx != nil {
		out.NetPeakBps = ptr(max(*peakTx, *peakRx))
	}
	if m := r.mem; m != nil {
		out.HostMemUsedBytes, out.HostMemTotalBytes = ptr(m.used), ptr(m.total)
	}
	if m := r.swap; m != nil {
		out.SwapUsedBytes, out.SwapTotalBytes = ptr(m.used), ptr(m.total)
	}
	if d := r.disk; d != nil {
		out.DiskUsedBytes, out.DiskTotalBytes, out.DiskFreeBytes = ptr(d.used), ptr(d.total), ptr(d.free)
	}
	if r.net != nil {
		var tx, rx uint64
		for _, n := range r.net {
			tx, rx = tx+n.tx, rx+n.rx
		}
		out.NetTotalTxBytes, out.NetTotalRxBytes = &tx, &rx
	}
	if r.tcp != nil && r.udp != nil {
		out.TotalSockets = ptr(*r.tcp + *r.udp)
	}
	return out
}

// stats returns the average and the peak of the samples that have a value.
func stats(samples []Sample, pick func(Sample) *float64) (avg, peak *float64) {
	var sum, highest float64
	count := 0
	for _, s := range samples {
		if v := pick(s); v != nil {
			sum, highest = sum+*v, max(highest, *v) // no value is negative
			count++
		}
	}
	if count == 0 {
		return nil, nil
	}
	return ptr(round1(sum / float64(count))), &highest
}

// ring keeps the latest samples in a fixed amount of memory.
type ring struct {
	items []Sample
	next  int // position of the next write
	full  bool
}

func (r *ring) push(s Sample) {
	r.items[r.next] = s
	r.next = (r.next + 1) % len(r.items)
	r.full = r.full || r.next == 0
}

// list returns a copy, oldest first.
func (r *ring) list() []Sample {
	if !r.full {
		return append([]Sample{}, r.items[:r.next]...)
	}
	return append(append([]Sample{}, r.items[r.next:]...), r.items[:r.next]...)
}

func ptr[T any](v T) *T { return &v }

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func percent(share float64) *float64 { return ptr(round1(min(max(share, 0), 1) * 100)) }
