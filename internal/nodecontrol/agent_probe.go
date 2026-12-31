package nodecontrol

// This file holds the measurements that an agent makes for the master: connections to other
// nodes and the download speed.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// peerProbeTimeout keeps the pause between two heartbeats far below offlineAfter.
	peerProbeTimeout = 5 * time.Second

	speedTestTimeout = 15 * time.Second
	// speedTestWindow and speedTestBytes end a test early, whichever comes first.
	speedTestWindow = 10 * time.Second
	speedTestBytes  = 200 << 20
)

// probePeers opens a TCP connection to each node at the same time and returns the results.
// Only a completed connection counts: a refused one proves that the machine runs, but not
// that it serves users.
func probePeers(ctx context.Context, requests []ProbeRequest) []ProbeResult {
	requests = requests[:min(len(requests), maxProbesPerSync)]
	if len(requests) == 0 {
		return nil
	}
	results := make([]ProbeResult, len(requests))
	var wg sync.WaitGroup
	for i, r := range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = ProbeResult{NodeID: r.NodeID}
			dialer := net.Dialer{Timeout: peerProbeTimeout}
			start := time.Now()
			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(r.Address, strconv.Itoa(r.Port)))
			if err != nil {
				results[i].Error = truncate(err.Error(), maxErrorLength)
				return
			}
			_ = conn.Close()
			results[i].Reachable, results[i].RTTMs = true, time.Since(start).Milliseconds()
		}()
	}
	wg.Wait()
	return results
}

// pollSpeedTest fetches the result of a finished test and starts one if it is due or wanted.
// The test runs in the background, because heartbeats must not wait for it.
func (a *Agent) pollSpeedTest(ctx context.Context, wanted bool) {
	select {
	case sample := <-a.speedResults:
		a.speedBusy = false
		if sample.DownloadMbps > 0 { // zero marks a failed test
			a.speed = &sample
		}
	default:
	}
	if a.opts.SpeedTestURL == "" || a.speedBusy || !wanted && time.Now().Before(a.nextSpeed) {
		return
	}
	a.speedBusy, a.nextSpeed = true, time.Now().Add(a.opts.SpeedTestInterval)
	go func() {
		sample, err := measureSpeed(ctx, a.opts.SpeedTestURL)
		if err != nil {
			// Not reported as a speed of zero: the test server may be the one that is down.
			a.opts.Logger.Warn("speed test failed", "error", err)
			sample = SpeedSample{}
		}
		a.speedResults <- sample // never blocks, as only one test runs at a time
	}()
}

// measureSpeed downloads from the URL for a limited time.
func measureSpeed(ctx context.Context, url string) (SpeedSample, error) {
	ctx, cancel := context.WithTimeout(ctx, speedTestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return SpeedSample{}, err
	}
	// Without a proxy: the connection of the node itself is measured.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true}}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return SpeedSample{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return SpeedSample{}, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	first := time.Now()
	var total int64
	buffer := make([]byte, 64<<10)
	for total < speedTestBytes && time.Since(first) < speedTestWindow {
		n, err := resp.Body.Read(buffer)
		total += int64(n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return SpeedSample{}, err
		}
	}
	elapsed := time.Since(first).Seconds()
	if total == 0 {
		return SpeedSample{}, errors.New("the test file is empty")
	}
	// On fast loopback links or low-resolution clocks (e.g. Windows), reading 1 MiB
	// can complete within a single clock tick; clamp to 1 microsecond so Mbps stays finite.
	if elapsed <= 0 {
		elapsed = 1e-6
	}
	return SpeedSample{
		DownloadMbps: float64(total) * 8 / 1e6 / elapsed, LatencyMs: float64(first.Sub(start).Microseconds()) / 1000,
	}, nil
}
