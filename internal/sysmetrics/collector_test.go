package sysmetrics

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func equal[T comparable](t *testing.T, what string, got *T, want T) {
	t.Helper()
	if got == nil {
		t.Errorf("%s: got nil, want %v", what, want)
	} else if *got != want {
		t.Errorf("%s: got %v, want %v", what, *got, want)
	}
}

// busy returns a reading after the given number of seconds: one of four CPU ticks is idle, and
// each second 1000 bytes are sent and 2000 received.
func busy(seconds uint64) reading {
	return reading{
		cpu:  &cpuTimes{total: 1000 + 400*seconds, idle: 500 + 100*seconds},
		mem:  &usage{total: 1000, used: 250, free: 750},
		swap: &usage{},
		disk: &usage{total: 1000, used: 450, free: 450},
		net:  map[string]netCounters{"eth0": {tx: 5000 + 1000*seconds, rx: 7000 + 2000*seconds}},
		tcp:  ptr(3), udp: ptr(2), uptime: ptr(int64(seconds)),
	}
}

func newTestCollector(capacity int) (*Collector, time.Time) {
	c := New(Options{Capacity: capacity, source: func() reading { return busy(0) }})
	return c, c.lastAt
}

func TestRingKeepsLatestSamples(t *testing.T) {
	r := ring{items: make([]Sample, 3)}
	if got := r.list(); len(got) != 0 {
		t.Fatalf("a new buffer contains %d samples", len(got))
	}
	for i := 1; i <= 7; i++ {
		r.push(Sample{TCPSockets: ptr(i)})
		got := r.list()
		if len(got) != min(i, 3) {
			t.Fatalf("%d samples after %d writes", len(got), i)
		}
		for j, s := range got {
			equal(t, "order", s.TCPSockets, i-len(got)+1+j)
		}
	}
	// The copy must not change with the buffer.
	old := r.list()
	r.push(Sample{TCPSockets: ptr(8)})
	equal(t, "copy", old[0].TCPSockets, 5)
}

func TestSnapshot(t *testing.T) {
	c, start := newTestCollector(4)
	first := c.Snapshot()
	if len(first.History) != 1 || first.HostCPUPct != nil || first.NetTxBps != nil || first.CPUAvgPct != nil || first.NetPeakBps != nil {
		t.Errorf("one sample cannot give a load or a rate: %+v", first)
	}
	equal(t, "memory", first.HostMemUsedPct, 25)

	c.record(busy(5), start.Add(5*time.Second))
	idle := busy(5)
	idle.cpu = &cpuTimes{total: idle.cpu.total + 100, idle: idle.cpu.idle + 100}
	c.record(idle, start.Add(10*time.Second))

	got := c.Snapshot()
	equal(t, "CPU", got.HostCPUPct, 0)
	equal(t, "average CPU", got.CPUAvgPct, 37.5)
	equal(t, "peak CPU", got.CPUPeakPct, 75)
	equal(t, "used memory", got.HostMemUsedBytes, 250)
	equal(t, "swap", got.SwapUsedPct, 0)
	equal(t, "total swap", got.SwapTotalBytes, 0)
	equal(t, "disk", got.DiskUsedPct, 50) // without the reserved blocks
	equal(t, "free disk", got.DiskFreeBytes, 450)
	equal(t, "upload", got.NetTxBps, 0)
	equal(t, "average upload", got.NetAvgTxBps, 4000)
	equal(t, "average download", got.NetAvgRxBps, 8000)
	equal(t, "peak", got.NetPeakBps, 16000)
	equal(t, "sent", got.NetTotalTxBytes, 10000)
	equal(t, "sockets", got.TotalSockets, 5)
	equal(t, "host uptime", got.HostUptimeSeconds, 5)
	if len(got.History) != 3 || !got.History[0].Timestamp.Before(got.History[2].Timestamp) {
		t.Errorf("unexpected history: %+v", got.History)
	}
}

// Without any host values, the JSON must still have arrays instead of null.
func TestSnapshotOfUnknownSystem(t *testing.T) {
	c := New(Options{source: func() reading { return reading{} }})
	c.record(reading{}, c.lastAt.Add(time.Second))
	got := c.Snapshot()
	if got.HostCPUPct != nil || got.HostMemUsedPct != nil || got.SwapUsedPct != nil || got.DiskUsedPct != nil ||
		got.NetTxBps != nil || got.NetTotalTxBytes != nil || got.TotalSockets != nil || got.HostUptimeSeconds != nil {
		t.Errorf("unknown values are not nil: %+v", got)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["server_ips"] == nil || fields["history"] == nil {
		t.Errorf("null instead of an array: %s", data)
	}
}

func TestRunSamplesInBackground(t *testing.T) {
	var reads atomic.Int64
	c := New(Options{Interval: time.Millisecond, Capacity: 5, source: func() reading {
		reads.Add(1)
		return busy(0)
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	for deadline := time.Now().Add(10 * time.Second); reads.Load() < 10; time.Sleep(time.Millisecond) {
		c.Snapshot() // for the race detector
		if time.Now().After(deadline) {
			t.Fatal("the collector does not sample")
		}
	}
	cancel()
	<-done
	if got := len(c.Snapshot().History); got != 5 {
		t.Errorf("got %d samples, want a full buffer of 5", got)
	}
}

func TestNetRates(t *testing.T) {
	before := map[string]netCounters{"eth0": {tx: 100, rx: 100}, "eth1": {tx: 9000, rx: 9000}}
	// eth1 was reset, and eth2 is new.
	after := map[string]netCounters{"eth0": {tx: 350, rx: 600}, "eth1": {tx: 1, rx: 1}, "eth2": {tx: 1 << 40, rx: 1 << 40}}
	tx, rx := netRates(before, after, 2*time.Second)
	equal(t, "upload", tx, 1000)
	equal(t, "download", rx, 2000)
	if tx, rx := netRates(before, after, 0); tx != nil || rx != nil {
		t.Error("a rate without elapsed time")
	}
}

func TestHostRead(t *testing.T) {
	dir := t.TempDir()
	empty := host{proc: dir}.read()
	if empty.cpu != nil || empty.load1 != nil || empty.mem != nil || empty.swap != nil || empty.net != nil ||
		empty.tcp != nil || empty.udp != nil || empty.uptime != nil {
		t.Errorf("values without procfs: %+v", empty)
	}
	if err := os.Mkdir(filepath.Join(dir, "net"), 0o700); err != nil {
		t.Fatal(err)
	}
	const counters = " 0 0 0 0 0 0 0 "
	for name, content := range map[string]string{
		"stat":    "cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 2 3 4 5\n",
		"loadavg": "0.42 0.30 0.20 1/234 5678\n",
		"uptime":  "12345.67 54321.00\n",
		"meminfo": "MemTotal:  1000 kB\nMemFree:  100 kB\nMemAvailable:  750 kB\nSwapTotal:  200 kB\nSwapFree:  150 kB\n",
		"net/dev": "Inter-|   Receive  |  Transmit\n face |bytes packets|bytes packets\n" +
			"    lo: 999" + counters + "999" + counters + "\n  eth0:1000" + counters + "2000" + counters +
			"\neth0.5: 7" + counters + "7" + counters + "\nveth1a: 7" + counters + "7" + counters + "\n",
		"net/tcp":  "  sl  local_address\n   0: a\n   1: b\n",
		"net/tcp6": "  sl  local_address\n   0: c\n",
		"net/udp":  "  sl  local_address\n", // and no IPv6
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := host{proc: dir}.read()
	equal(t, "CPU", got.cpu, cpuTimes{total: 1000, idle: 800})
	equal(t, "load", got.load1, 0.42)
	equal(t, "uptime", got.uptime, 12345)
	equal(t, "memory", got.mem, usage{total: 1000 << 10, used: 250 << 10, free: 750 << 10})
	equal(t, "swap", got.swap.pct(), 25)
	equal(t, "TCP", got.tcp, 3)
	equal(t, "UDP", got.udp, 0)
	if want := (netCounters{rx: 1000, tx: 2000}); len(got.net) != 1 || got.net["eth0"] != want {
		t.Errorf("unexpected interfaces: %+v", got.net)
	}
}

func TestParsersRejectBrokenInput(t *testing.T) {
	for _, broken := range []string{"", "cpu 1 2", "cpu a b c d e f", "intr 1 2 3 4 5 6"} {
		if parseCPUTimes(broken) != nil {
			t.Errorf("%q was accepted", broken)
		}
	}
	if mem, _ := parseMeminfo("MemTotal: 0 kB\nMemAvailable: 0 kB\n"); mem != nil || parseLoad1("NaN 1 1") != nil || parseUptime("Inf") != nil {
		t.Error("unusable values were accepted")
	}
	if cpuLoad(&cpuTimes{total: 10, idle: 5}, &cpuTimes{total: 20, idle: 4}) != nil {
		t.Error("a counter that runs backwards gave a load")
	}
}

func TestServerAddressesFromProcfs(t *testing.T) {
	const trie = `Main:
  +-- 0.0.0.0/0 3 0 5
     |-- 0.0.0.0
        /0 universe UNICAST
Local:
     |-- 127.0.0.1
        /32 host LOCAL
     |-- 192.0.2.0
        /24 link UNICAST
     |-- 192.0.2.7
        /32 host LOCAL
     |-- 192.0.2.255
        /32 link BROADCAST
`
	var got []string
	for _, a := range append(parseFibTrie(trie), parseIfInet6("20010db8000000000000000000000007 02 40 00 80 eth0\nbroken\n")...) {
		got = append(got, a.String())
	}
	if want := []string{"127.0.0.1", "192.0.2.7", "2001:db8::7"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
