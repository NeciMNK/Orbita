package nodecontrol

// This file reads the per-user traffic counters and the addresses of connected users from
// the local Xray. It runs Xray's own "api" commands, which keeps a gRPC client library out
// of the agent.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const statsTimeout = 5 * time.Second

// XrayStats is a TrafficSource for an Xray that runs a config from
// Hub.SetInbounds.
type XrayStats struct {
	Binary string // path of the xray executable
}

// query runs "xray api" with a command and its arguments.
func (x XrayStats) query(ctx context.Context, command string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, statsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, x.Binary, append([]string{"api", command, "--server=" + StatsAPIAddr}, args...)...)
	cmd.Env = []string{} // the agent's environment is none of Xray's business
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("query xray %s: %w", command, err)
	}
	return output, nil
}

// Counters implements TrafficSource.
func (x XrayStats) Counters(ctx context.Context) (map[string]UserTraffic, error) {
	// The counters are read without -reset: a reset would lose the bytes if the
	// output did not arrive.
	output, err := x.query(ctx, "statsquery", "-pattern", "user>>>")
	if err != nil {
		return nil, err
	}
	return parseStats(output)
}

// Online returns the addresses from which each user is connected now. It is a
// shaper.OnlineSource. Xray versions whose command lacks the -all flag give an error.
func (x XrayStats) Online(ctx context.Context) (map[string][]netip.Addr, error) {
	output, err := x.query(ctx, "statsonlineiplist", "-all")
	if err != nil {
		return nil, err
	}
	return parseOnline(output)
}

// parseOnline decodes {"users":[{"email":"ID","ips":[{"ip":"192.0.2.1"}]}]}.
func parseOnline(data []byte) (map[string][]netip.Addr, error) {
	var doc struct {
		Users []struct {
			Email string `json:"email"`
			IPs   []struct {
				IP string `json:"ip"`
			} `json:"ips"`
		} `json:"users"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode xray online users: %w", err)
	}
	online := make(map[string][]netip.Addr, len(doc.Users))
	for _, u := range doc.Users {
		for _, entry := range u.IPs {
			// IPv6 addresses come in brackets. Anything else, such as the path of a Unix socket,
			// is no address that could be limited.
			if a, err := netip.ParseAddr(strings.Trim(entry.IP, "[]")); err == nil {
				online[u.Email] = append(online[u.Email], a)
			}
		}
	}
	return online, nil
}

// parseStats decodes {"stat":[{"name":"user>>>ID>>>traffic>>>uplink","value":1}]}.
func parseStats(data []byte) (map[string]UserTraffic, error) {
	var doc struct {
		Stat []struct {
			Name string `json:"name"`
			// Depending on the Xray version this is a number, a string, or absent
			// for zero.
			Value json.RawMessage `json:"value"`
		} `json:"stat"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode xray stats: %w", err)
	}
	counters := make(map[string]UserTraffic)
	for _, stat := range doc.Stat {
		parts := strings.Split(stat.Name, ">>>")
		if len(parts) != 4 || parts[0] != "user" || parts[2] != "traffic" || len(stat.Value) == 0 {
			continue
		}
		value, err := strconv.ParseInt(strings.Trim(string(stat.Value), `"`), 10, 64)
		if err != nil || value < 0 {
			return nil, fmt.Errorf("decode xray stats: invalid value %s", stat.Value)
		}
		user := counters[parts[1]]
		user.User = parts[1]
		switch parts[3] {
		case "uplink":
			user.UplinkBytes = value
		case "downlink":
			user.DownlinkBytes = value
		}
		counters[parts[1]] = user
	}
	return counters, nil
}
