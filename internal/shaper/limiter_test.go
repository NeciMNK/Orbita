package shaper

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const testBps = 8_000_000 // 1 MB/s

// transfer sends size bytes over each of several connections at the same time and returns how
// long all of them took together.
func transfer(t *testing.T, limiters []*UserLimiter, size int, upload bool) time.Duration {
	t.Helper()
	var wg sync.WaitGroup
	start := time.Now()
	for _, limiter := range limiters {
		device, node := net.Pipe()
		limited := limiter.Conn(node)
		from, to := device, limited
		if !upload {
			from, to = limited, device
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			defer from.Close()
			if _, err := from.Write(make([]byte, size)); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if n, err := io.Copy(io.Discard, to); err != nil || n != int64(size) {
				t.Errorf("received %d bytes: %v", n, err)
			}
		}()
	}
	wg.Wait()
	return time.Since(start)
}

// TestDevicesShareOneLimit is the central promise: two devices together get the cap once. The
// lower bound is exact, since a bucket never grants more than its burst in advance. The upper one
// is generous, because a busy machine can only be slower.
func TestDevicesShareOneLimit(t *testing.T) {
	const size = 200_000
	burst := testBps / 8 * burstTime.Seconds()
	want := time.Duration((2*size - burst) / (testBps / 8) * float64(time.Second))
	for _, upload := range []bool{true, false} {
		var limits UserLimits
		limits.Set([]UserLimit{
			{UserID: "alice", UploadBps: testBps, DownloadBps: testBps},
			{UserID: "bob", UploadBps: testBps, DownloadBps: testBps},
		})
		got := transfer(t, []*UserLimiter{limits.For("alice"), limits.For("alice")}, size, upload)
		if got < want-5*time.Millisecond || got > 3*want {
			t.Errorf("upload %t: two devices of one user took %v, want about %v", upload, got, want)
		}
		// Different users do not share: both finish in the time of one.
		if got := transfer(t, []*UserLimiter{limits.For("alice"), limits.For("bob")}, size, upload); got >= want {
			t.Errorf("upload %t: two users took %v, as if they shared a limit", upload, got)
		}
	}
}

func TestDirectionsAreSeparate(t *testing.T) {
	var limits UserLimits
	limits.Set([]UserLimit{{UserID: "alice", UploadBps: 8_000}}) // 1 KB/s
	if got := transfer(t, []*UserLimiter{limits.For("alice")}, 1<<20, false); got > time.Second {
		t.Errorf("an upload limit slowed the download down to %v", got)
	}
}

func TestLimitsChangeForOpenConnections(t *testing.T) {
	var limits UserLimits
	before := limits.For("alice") // connected before there was a limit
	limits.Set([]UserLimit{LimitFromMbps("alice", 8)})
	if after := limits.For("alice"); after != before {
		t.Error("a new connection got a limiter of its own, and thus the cap twice")
	}
	if before.Download.rate != 1_000_000 || before.Upload.rate != 1_000_000 {
		t.Errorf("got rates %v and %v", before.Upload.rate, before.Download.rate)
	}
	limits.Set(nil)
	if before.Download.rate != 0 || len(limits.snapshot()) != 0 {
		t.Error("the limit was not lifted")
	}
}

func TestCloseEndsWaiting(t *testing.T) {
	var limits UserLimits
	limits.Set([]UserLimit{{UserID: "alice", DownloadBps: 8}}) // 1 byte per second
	device, node := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, device) }()
	conn := limits.For("alice").Conn(node)
	failed := make(chan error, 1)
	go func() {
		_, err := conn.Write(make([]byte, 1<<20))
		failed <- err
	}()
	time.Sleep(20 * time.Millisecond)
	_ = conn.Close()
	select {
	case err := <-failed:
		if err == nil {
			t.Error("the write succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the write still waits for bandwidth")
	}
}

func TestWriterHandlesEmptyAndFailedWrites(t *testing.T) {
	var limiter UserLimiter
	var out bytes.Buffer
	w := NewWriter(context.Background(), &out, &limiter.Upload)
	if n, err := w.Write(nil); n != 0 || err != nil {
		t.Errorf("empty write: %d, %v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n, err := NewWriter(ctx, &out, &limiter.Upload).Write([]byte("x")); n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("after the end: %d, %v", n, err)
	}
}

func addresses(list ...string) (out []netip.Addr) {
	for _, a := range list {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestUserPlanner(t *testing.T) {
	limits := &UserLimits{}
	online := map[string][]netip.Addr{}
	asked := 0
	planner := &UserPlanner{Limits: limits, Interface: "eth0", Online: func(context.Context) (map[string][]netip.Addr, error) {
		asked++
		return online, nil
	}}
	clients := func() []Client {
		t.Helper()
		plan, err := planner.Plan(context.Background())
		if err != nil || plan.LinkMbps != MaxMbps {
			t.Fatalf("got %+v, %v", plan, err)
		}
		if _, err := Commands(plan); err != nil {
			t.Fatal(err)
		}
		return plan.Clients
	}
	client := func(mbps int, list ...string) Client {
		return Client{Addresses: addresses(list...), Tier: SpeedTier{Name: "user", MaxMbps: mbps}, UploadMbps: mbps}
	}
	if got := clients(); len(got) != 0 || asked != 0 {
		t.Errorf("without limits: %+v after %d queries", got, asked)
	}

	limits.Set([]UserLimit{LimitFromMbps("a", 10), LimitFromMbps("b", 20), LimitFromMbps("c", 30), {UserID: "d", UploadBps: 1, DownloadBps: 1}})
	for name, c := range map[string]struct {
		online map[string][]netip.Addr
		want   []Client
	}{
		"nobody": {nil, []Client{}},
		"several devices, one client": {
			map[string][]netip.Addr{"a": addresses("192.0.2.2", "2001:db8::1", "192.0.2.1", "::ffff:192.0.2.1")},
			[]Client{client(10, "192.0.2.1", "192.0.2.2", "2001:db8::1")},
		},
		"fractions are rounded up": {map[string][]netip.Addr{"d": addresses("192.0.2.1")}, []Client{client(1, "192.0.2.1")}},
		"shared address": {
			map[string][]netip.Addr{"a": addresses("192.0.2.1", "192.0.2.9"), "b": addresses("192.0.2.9")},
			[]Client{client(30, "192.0.2.1", "192.0.2.9")},
		},
		"a user who joins two groups": {
			map[string][]netip.Addr{"a": addresses("192.0.2.1"), "b": addresses("192.0.2.2"), "c": addresses("192.0.2.3", "192.0.2.2", "192.0.2.1")},
			[]Client{client(60, "192.0.2.1", "192.0.2.2", "192.0.2.3")},
		},
		"shared with an unlimited user": {
			map[string][]netip.Addr{"a": addresses("192.0.2.1", "192.0.2.9"), "free": addresses("192.0.2.9")},
			[]Client{client(10, "192.0.2.1")},
		},
		"local proxy": {map[string][]netip.Addr{"a": addresses("127.0.0.1", "::1")}, []Client{}},
	} {
		online = c.online
		if got := clients(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

func TestUploadPolicerIsShared(t *testing.T) {
	commands, err := Commands(Plan{Interface: "eth0", LinkMbps: 1000, Clients: []Client{
		{Addresses: addresses("192.0.2.1", "2001:db8::1"), Tier: SpeedTier{Name: "user", MaxMbps: 50}, UploadMbps: 50},
		{Addresses: addresses("192.0.2.2"), Tier: SpeedTier{Name: "user", MaxMbps: 5}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, args := range commands {
		if line := strings.Join(args, " "); strings.Contains(line, " ffff: ") {
			got = append(got, line)
		}
	}
	want := []string{
		"qdisc add dev eth0 handle ffff: ingress",
		"filter add dev eth0 parent ffff: protocol ip prio 1 u32 match ip src 192.0.2.1/32 flowid :1 action police index 65536 rate 50mbit burst 312500 conform-exceed drop/ok",
		"filter add dev eth0 parent ffff: protocol ipv6 prio 2 u32 match ip6 src 2001:db8::1/128 flowid :1 action police index 65536",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// batchRunner is a fakeRunner that accepts many commands at once.
type batchRunner struct {
	fakeRunner
	batches int
}

func (b *batchRunner) RunBatch(context.Context, [][]string) error {
	b.batches++
	return nil
}

func TestPusherRemovesShaping(t *testing.T) {
	ctx, runner := context.Background(), &batchRunner{}
	var plan Plan
	p := &Pusher{Runner: runner, Source: func(context.Context) (Plan, error) { return plan, nil }}
	if changed, err := p.Push(ctx); changed || err != nil || len(runner.commands) != 0 {
		t.Errorf("an empty plan touched a foreign interface: %t, %v, %q", changed, err, runner.commands)
	}
	plan = Plan{Interface: "eth0", LinkMbps: 100, Clients: []Client{
		{Addresses: addresses("192.0.2.1"), Tier: SpeedTier{Name: "user", MaxMbps: 5}, UploadMbps: 5},
	}}
	if changed, err := p.Push(ctx); !changed || err != nil || runner.batches != 1 {
		t.Errorf("got %t, %v after %d batches", changed, err, runner.batches)
	}
	runner.commands = nil
	plan = Plan{}
	want := []string{"tc qdisc del dev eth0 ingress", clearCommand}
	if changed, err := p.Push(ctx); !changed || err != nil || !reflect.DeepEqual(runner.commands, want) {
		t.Errorf("got %t, %v, %q", changed, err, runner.commands)
	}
	if err := p.Clear(ctx); err != nil || len(runner.commands) != len(want) {
		t.Errorf("cleared twice: %v, %q", err, runner.commands)
	}
}
