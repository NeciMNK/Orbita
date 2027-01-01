package main

// This file enforces the speed limits of users on this server.
//
// Data flow: the agent puts the limits of the applied state into a shaper.UserLimits. In every
// interval, a shaper.Pusher joins them with the addresses that Xray reports for connected users and
// updates the traffic control of the kernel.
//
// Boundary: this needs Linux, tc and CAP_NET_ADMIN. Without them the node serves its users without
// limits, which is logged: a missing privilege must not take a node down.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/config"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// capNetAdmin is the bit of CAP_NET_ADMIN in the capability sets of Linux.
const capNetAdmin = 12

// startLimits enforces the limits until ctx ends. The returned function waits for that and removes
// the limits from the interface; call it after Xray has stopped.
func startLimits(ctx context.Context, logger *slog.Logger, cfg config.Config, limits *shaper.UserLimits, online shaper.OnlineSource) func() {
	iface, err := shapingInterface(cfg.ShapingInterface)
	if err != nil {
		logger.Warn("speed limits of users are not enforced on this node", "reason", err.Error())
		return func() {}
	}
	planner := &shaper.UserPlanner{Limits: limits, Online: online, Interface: iface, LinkMbps: cfg.LinkMbps}
	pusher := &shaper.Pusher{Source: planner.Plan, Runner: shaper.ExecRunner{}, Logger: logger}
	done := make(chan struct{})
	go func() {
		defer close(done)
		pusher.Run(ctx)
	}()
	logger.Info("speed limits of users are enforced", "interface", iface)
	return func() {
		<-done // the methods of a pusher must not overlap
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := pusher.Clear(cleanup); err != nil {
			logger.Warn("could not remove the speed limits", "error", err)
		}
	}
}

// shapingInterface returns the interface to shape, or why this process cannot do it. An empty name
// selects the interface of the default route.
func shapingInterface(name string) (string, error) {
	if runtime.GOOS != "linux" {
		return "", errors.New("traffic control needs Linux")
	}
	if _, err := exec.LookPath("tc"); err != nil {
		return "", errors.New("the command tc (package iproute2) is missing")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "", err
	}
	// Not the user ID: a service can have the capability without being root, and root in a
	// container often lacks it.
	if !hasCapability(status, capNetAdmin) {
		return "", errors.New("the agent lacks CAP_NET_ADMIN; see install-node.sh --speed-limits")
	}
	if name != "" {
		return name, nil
	}
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", err
	}
	if name = defaultRouteInterface(routes); name == "" {
		return "", errors.New("there is no IPv4 default route, set ORBITA_SHAPING_INTERFACE")
	}
	return name, nil
}

// hasCapability looks up a bit in the effective set of a /proc/<pid>/status file.
func hasCapability(status []byte, bit int) bool {
	for line := range bytes.Lines(status) {
		if value, ok := strings.CutPrefix(string(line), "CapEff:"); ok {
			set, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
			return err == nil && set>>bit&1 == 1
		}
	}
	return false
}

// defaultRouteInterface returns the interface of the default route with the lowest metric from a
// /proc/net/route file, or an empty string.
func defaultRouteInterface(routes []byte) string {
	best, bestMetric := "", 0
	scanner := bufio.NewScanner(bytes.NewReader(routes))
	for scanner.Scan() {
		// Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
		fields := strings.Fields(scanner.Text())
		if len(fields) < 8 || fields[1] != "00000000" || fields[7] != "00000000" {
			continue
		}
		metric, err := strconv.Atoi(fields[6])
		if err == nil && (best == "" || metric < bestMetric) {
			best, bestMetric = fields[0], metric
		}
	}
	return best
}
