package nodecontrol

// This file reads the per-user traffic counters of the local Xray. It runs
// Xray's own "api statsquery" command, which keeps a gRPC client library out of
// the agent.

import (
	"context"
	"encoding/json"
	"fmt"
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

// Counters implements TrafficSource.
func (x XrayStats) Counters(ctx context.Context) (map[string]UserTraffic, error) {
	ctx, cancel := context.WithTimeout(ctx, statsTimeout)
	defer cancel()
	// The counters are read without -reset: a reset would lose the bytes if the
	// output did not arrive.
	cmd := exec.CommandContext(ctx, x.Binary, "api", "statsquery", "--server="+StatsAPIAddr, "-pattern", "user>>>")
	cmd.Env = []string{} // the agent's environment is none of Xray's business
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("query xray stats: %w", err)
	}
	return parseStats(output)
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
