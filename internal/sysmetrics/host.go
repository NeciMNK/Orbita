package sysmetrics

// This file reads the state of the machine. Every value fails on its own and is then nil, as
// containers and sandboxes often hide only some of the files.

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// reading is what the kernel reports at one point in time. Counters run since the boot.
type reading struct {
	cpu       *cpuTimes
	load1     *float64
	mem, swap *usage
	disk      *usage
	net       map[string]netCounters // by interface; nil if unknown
	tcp, udp  *int
	uptime    *int64
	ips       []string
}

type cpuTimes struct{ total, idle uint64 }

// usage is an amount of memory or disk space in bytes. Free may be less than total - used,
// because file systems reserve blocks for root.
type usage struct{ total, used, free uint64 }

// pct returns the used share like df(1), which leaves out reserved blocks. A machine without
// swap has a total of zero and uses nothing of it.
func (u *usage) pct() *float64 {
	if u == nil {
		return nil
	}
	if u.used+u.free == 0 {
		return ptr(0.0)
	}
	return percent(float64(u.used) / float64(u.used+u.free))
}

type netCounters struct{ rx, tx uint64 }

// host reads from procfs, whose directory differs only in tests.
type host struct{ proc string }

func (h host) read() reading {
	text := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(h.proc, name)) // missing on other systems than Linux
		return string(data)
	}
	out := reading{
		cpu: parseCPUTimes(text("stat")), load1: parseLoad1(text("loadavg")), disk: diskUsage("/"),
		net: parseNetDev(text("net/dev")), uptime: parseUptime(text("uptime")), ips: h.serverIPs(text),
		tcp: h.sockets("net/tcp", "net/tcp6"), udp: h.sockets("net/udp", "net/udp6"),
	}
	out.mem, out.swap = parseMeminfo(text("meminfo"))
	return out
}

// sockets counts the entries of both files. Without IPv6, the second one does not exist.
func (h host) sockets(v4, v6 string) *int {
	count, err := countEntries(filepath.Join(h.proc, v4))
	if err != nil {
		return nil
	}
	if more, err := countEntries(filepath.Join(h.proc, v6)); err == nil {
		count += more
	}
	return &count
}

// countEntries counts the lines below the header without keeping the file in memory: a busy
// proxy has one line for each of its many thousand connections.
func countEntries(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	lines, buffer := 0, make([]byte, 64<<10)
	for {
		n, err := f.Read(buffer)
		lines += bytes.Count(buffer[:n], []byte{'\n'})
		if err == io.EOF {
			return max(lines-1, 0), nil
		}
		if err != nil {
			return 0, err
		}
	}
}

// parseCPUTimes reads the first line of /proc/stat, the sum over all processors.
func parseCPUTimes(stat string) *cpuTimes {
	line, _, _ := strings.Cut(stat, "\n")
	fields := strings.Fields(line)
	if len(fields) < 6 || fields[0] != "cpu" {
		return nil
	}
	var out cpuTimes
	// user, nice, system, idle, iowait, irq, softirq, steal. The guest times that follow are
	// already part of user and nice.
	for i, field := range fields[1:min(len(fields), 9)] {
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return nil
		}
		out.total += n
		if i == 3 || i == 4 {
			out.idle += n
		}
	}
	return &out
}

// cpuLoad returns the load between two readings.
func cpuLoad(before, after *cpuTimes) *float64 {
	// The idle counter may run backwards a little, which must not wrap around.
	if before == nil || after == nil || after.total <= before.total || after.idle < before.idle {
		return nil
	}
	return percent(1 - float64(after.idle-before.idle)/float64(after.total-before.total))
}

// parseMeminfo returns the usage of memory and swap. MemAvailable, unlike MemFree, counts the
// caches that the kernel gives up on demand.
func parseMeminfo(meminfo string) (mem, swap *usage) {
	values := make(map[string]uint64)
	for line := range strings.Lines(meminfo) {
		name, rest, _ := strings.Cut(line, ":")
		if fields := strings.Fields(rest); len(fields) > 0 {
			if n, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
				values[name] = n << 10 // the file counts in KiB
			}
		}
	}
	pair := func(totalKey, freeKey string) *usage {
		total, known := values[totalKey]
		free, ok := values[freeKey]
		if !known || !ok {
			return nil
		}
		free = min(free, total)
		return &usage{total: total, used: total - free, free: free}
	}
	if mem = pair("MemTotal", "MemAvailable"); mem != nil && mem.total == 0 {
		mem = nil
	}
	return mem, pair("SwapTotal", "SwapFree")
}

func parseLoad1(loadavg string) *float64 {
	first, _, _ := strings.Cut(loadavg, " ")
	return parseFinite(first)
}

func parseUptime(uptime string) *int64 {
	first, _, _ := strings.Cut(uptime, " ")
	seconds := parseFinite(first)
	if seconds == nil {
		return nil
	}
	return ptr(int64(*seconds))
}

// parseFinite refuses NaN and infinity, which JSON cannot express.
func parseFinite(text string) *float64 {
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

// virtualInterfaces are the name prefixes of interfaces whose traffic passes through a physical
// one as well, so that it would count twice: containers, bridges, tunnels and bonds.
var virtualInterfaces = []string{"veth", "docker", "br", "virbr", "cni", "flannel", "cali", "tun", "tap", "wg", "warp", "ifb", "dummy", "bond", "team"}

// parseNetDev returns the counters of the physical interfaces in /proc/net/dev.
func parseNetDev(text string) map[string]netCounters {
	var out map[string]netCounters
	for line := range strings.Lines(text) {
		name, rest, found := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		fields := strings.Fields(rest)
		if !found || len(fields) < 9 { // the header has no colon
			continue
		}
		rx, errRx := strconv.ParseUint(fields[0], 10, 64)
		tx, errTx := strconv.ParseUint(fields[8], 10, 64)
		if errRx != nil || errTx != nil {
			continue
		}
		if out == nil {
			out = make(map[string]netCounters)
		}
		// A dot marks a VLAN such as eth0.100, which is part of eth0.
		if name == "lo" || strings.Contains(name, ".") ||
			slices.ContainsFunc(virtualInterfaces, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) {
			continue
		}
		out[name] = netCounters{rx: rx, tx: tx}
	}
	return out
}

// netRates returns the traffic between two readings in bits per second. It compares each
// interface with itself: one that appears or starts from zero must not show up as a peak.
func netRates(before, after map[string]netCounters, elapsed time.Duration) (tx, rx *float64) {
	if before == nil || after == nil || elapsed <= 0 {
		return nil, nil
	}
	var sent, received uint64
	for name, now := range after {
		if old, ok := before[name]; ok && now.tx >= old.tx && now.rx >= old.rx {
			sent, received = sent+now.tx-old.tx, received+now.rx-old.rx
		}
	}
	rate := func(bytes uint64) *float64 { return ptr(math.Round(float64(bytes) * 8 / elapsed.Seconds())) }
	return rate(sent), rate(received)
}

// serverIPs returns the addresses of all interfaces except for loopback and link-local ones.
func (h host) serverIPs(text func(string) string) []string {
	var found []netip.Addr
	if interfaces, err := net.Interfaces(); err == nil {
		for _, i := range interfaces {
			if i.Flags&net.FlagUp == 0 {
				continue
			}
			addrs, _ := i.Addrs() // the interface may just have disappeared
			for _, a := range addrs {
				if prefix, err := netip.ParsePrefix(a.String()); err == nil {
					found = append(found, prefix.Addr())
				}
			}
		}
	} else {
		// The systemd unit of the panel forbids netlink sockets, which Go needs on Linux. The
		// same addresses are in procfs, so the sandbox can stay as strict as it is.
		found = append(parseFibTrie(text("net/fib_trie")), parseIfInet6(text("net/if_inet6"))...)
	}
	found = slices.DeleteFunc(found, func(a netip.Addr) bool {
		return a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified()
	})
	slices.SortFunc(found, netip.Addr.Compare) // IPv4 first
	var out []string
	for _, a := range slices.Compact(found) {
		out = append(out, a.String())
	}
	return out
}

// parseFibTrie returns the own IPv4 addresses in /proc/net/fib_trie: the leaves ("|-- address")
// that are followed by a route of the type "host LOCAL".
func parseFibTrie(text string) []netip.Addr {
	var out []netip.Addr
	var leaf netip.Addr
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if address, ok := strings.CutPrefix(line, "|-- "); ok {
			leaf, _ = netip.ParseAddr(address)
		} else if strings.HasSuffix(line, "/32 host LOCAL") && leaf.IsValid() {
			out = append(out, leaf)
		}
	}
	return out
}

// parseIfInet6 returns the IPv6 addresses in /proc/net/if_inet6: 32 hexadecimal digits at the
// start of each line.
func parseIfInet6(text string) []netip.Addr {
	var out []netip.Addr
	for line := range strings.Lines(text) {
		digits, _, _ := strings.Cut(line, " ")
		if raw, err := hex.DecodeString(digits); err == nil && len(raw) == 16 {
			out = append(out, netip.AddrFrom16([16]byte(raw)))
		}
	}
	return out
}
