package shaper

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

func testPlan() Plan {
	return Plan{
		Interface: "eth0", LinkMbps: 1000, Groups: []GroupSpeedLimit{{GroupID: "free", GuaranteedMbps: 200, FloatingCapMbps: 200}},
		Clients: []Client{
			{
				Addresses: []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")},
				Tier:      SpeedTier{Name: "Basic", MinMbps: 10, MaxMbps: 50}, GroupID: "free",
			},
			{Addresses: []netip.Addr{netip.MustParseAddr("::ffff:192.0.2.2")}, Tier: SpeedTier{Name: "Unlimited"}},
		},
	}
}

func TestCommands(t *testing.T) {
	commands, err := Commands(testPlan())
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(commands))
	for i, args := range commands {
		got[i] = strings.Join(args, " ")
	}
	want := []string{
		"qdisc add dev eth0 root handle 1: htb default ffff",
		"class add dev eth0 parent 1: classid 1:1 htb rate 1000mbit ceil 1000mbit",
		"class add dev eth0 parent 1:1 classid 1:ffff htb rate 1mbit ceil 1000mbit",
		"qdisc add dev eth0 parent 1:ffff fq_codel",
		"class add dev eth0 parent 1:1 classid 1:2 htb rate 200mbit ceil 200mbit",
		"class add dev eth0 parent 1:2 classid 1:3 htb rate 10mbit ceil 50mbit",
		"qdisc add dev eth0 parent 1:3 fq_codel",
		"filter add dev eth0 parent 1: protocol ip prio 1 u32 match ip dst 192.0.2.1/32 flowid 1:3",
		"filter add dev eth0 parent 1: protocol ipv6 prio 2 u32 match ip6 dst 2001:db8::1/128 flowid 1:3",
		"class add dev eth0 parent 1:1 classid 1:4 htb rate 1mbit ceil 1000mbit",
		"qdisc add dev eth0 parent 1:4 fq_codel",
		"filter add dev eth0 parent 1: protocol ip prio 1 u32 match ip dst 192.0.2.2/32 flowid 1:4",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestCommandsRespectTheLink(t *testing.T) {
	p := testPlan()
	p.LinkMbps = 5 // less than the tier guarantees
	commands, err := Commands(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(commands[5], " "); !strings.HasSuffix(got, "rate 5mbit ceil 5mbit") {
		t.Errorf("unexpected class: %s", got)
	}
}

func TestCommandsReject(t *testing.T) {
	for name, change := range map[string]func(*Plan){
		"no interface": func(p *Plan) { p.Interface = "" }, "option": func(p *Plan) { p.Interface = "-force" },
		"words": func(p *Plan) { p.Interface = "eth0 root" }, "long interface": func(p *Plan) { p.Interface = strings.Repeat("a", 16) },
		"link": func(p *Plan) { p.LinkMbps = 0 }, "group limit": func(p *Plan) { p.Groups[0].FloatingCapMbps = 0 },
		"double group":  func(p *Plan) { p.Groups = append(p.Groups, p.Groups[0]) },
		"unknown group": func(p *Plan) { p.Clients[1].GroupID = "x" }, "tier": func(p *Plan) { p.Clients[0].Tier.MinMbps = 60 },
		"no address": func(p *Plan) { p.Clients[0].Addresses = nil }, "zero address": func(p *Plan) { p.Clients[0].Addresses[0] = netip.Addr{} },
		"double address": func(p *Plan) { p.Clients[1].Addresses[0] = netip.MustParseAddr("192.0.2.1") },
		"zone":           func(p *Plan) { p.Clients[0].Addresses[1] = netip.MustParseAddr("fe80::1%eth0") },
		"too many":       func(p *Plan) { p.Clients = make([]Client, 1<<16) },
	} {
		p := testPlan()
		change(&p)
		if _, err := Commands(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSpeedTierValidate(t *testing.T) {
	for _, tier := range []SpeedTier{{Name: "a"}, {Name: "a", MinMbps: 5, MaxMbps: 5}, {Name: "a", MinMbps: 5}} {
		if err := tier.Validate(); err != nil {
			t.Errorf("%+v refused: %v", tier, err)
		}
	}
	for _, tier := range []SpeedTier{
		{}, {Name: " a"}, {Name: "a\n"}, {Name: strings.Repeat("a", 65)}, {Name: "a", MinMbps: -1}, {Name: "a", MaxMbps: -1},
		{Name: "a", MinMbps: 6, MaxMbps: 5}, {Name: "a", MaxMbps: MaxMbps + 1},
	} {
		if tier.Validate() == nil {
			t.Errorf("%+v accepted", tier)
		}
	}
}

// fakeRunner records commands. Commands containing failOn fail; onRun is optional.
type fakeRunner struct {
	commands []string
	failOn   string
	onRun    func()
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) error {
	command := name + " " + strings.Join(args, " ")
	f.commands = append(f.commands, command)
	if f.onRun != nil {
		f.onRun()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.failOn != "" && strings.Contains(command, f.failOn) {
		return errors.New("refused")
	}
	return nil
}

const clearCommand = "tc qdisc del dev eth0 root"

func TestApply(t *testing.T) {
	ctx := context.Background()
	// "qdisc del" fails on an interface without shaping, which is no problem.
	runner := &fakeRunner{failOn: "qdisc del"}
	if err := Apply(ctx, runner, testPlan()); err != nil {
		t.Fatal(err)
	}
	if len(runner.commands) != 13 || runner.commands[0] != clearCommand || !strings.HasPrefix(runner.commands[1], "tc qdisc add") {
		t.Errorf("unexpected commands: %q", runner.commands)
	}

	runner = &fakeRunner{failOn: "filter add"}
	if err := Apply(ctx, runner, testPlan()); err == nil || runner.commands[len(runner.commands)-1] != clearCommand {
		t.Errorf("a partial tree remains (%v): %q", err, runner.commands)
	}

	runner = &fakeRunner{}
	if err := Apply(ctx, runner, Plan{Interface: "eth0"}); err == nil || len(runner.commands) != 0 {
		t.Errorf("an invalid plan changed the interface (%v): %q", err, runner.commands)
	}
	if err := Clear(ctx, runner, "eth0; reboot"); err == nil || len(runner.commands) != 0 {
		t.Errorf("invalid interface: %v, %q", err, runner.commands)
	}
}

func TestApplyCleansUpAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runner := &fakeRunner{}
	runner.onRun = func() {
		if len(runner.commands) == 4 {
			cancel()
		}
	}
	err := Apply(ctx, runner, testPlan())
	// The cleanup itself must succeed, or its error would be reported as well.
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "remove partial shaping") ||
		runner.commands[len(runner.commands)-1] != clearCommand {
		t.Errorf("got %v after %q", err, runner.commands)
	}
}

func TestDetectSpeedDrop(t *testing.T) {
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	result := func(node string, hour int, mbps float64) SpeedTestResult {
		return SpeedTestResult{NodeID: node, DownloadMbps: mbps, MeasuredAt: start.Add(time.Duration(hour) * time.Hour)}
	}
	// The failed test at hour 2 must not lower the baseline of 100.
	history := []SpeedTestResult{
		result("n", 3, 104), result("n", 1, 100), result("n", 2, 0), result("n", 0, 98), result("n", 4, 102), result("other", 4, 1),
	}
	latest := result("n", 5, 40)
	drop, ok := DetectSpeedDrop(append(history, latest), latest, 50)
	if !ok || drop.BaselineMbps != 100 || drop.DropPercent != 60 || drop.CurrentMbps != 40 {
		t.Errorf("got %+v, %v", drop, ok)
	}
	if n := drop.Notification("Node 1"); n.Event != "speed_drop" || !strings.Contains(n.Message, "60%") || !n.At.Equal(latest.MeasuredAt) {
		t.Errorf("unexpected notification: %+v", n)
	}

	for name, c := range map[string]struct {
		history   []SpeedTestResult
		latest    float64
		threshold float64
		want      bool
	}{
		"exactly the threshold": {history, 50, 50, true}, "just above": {history, 50.1, 50, false}, "faster": {history, 200, 50, false},
		"default threshold": {history, 50, 0, true}, "strict threshold": {history, 89, 10, true}, "short history": {history[:2], 1, 50, false},
		"no baseline": {[]SpeedTestResult{result("n", 0, 0), result("n", 1, 0), result("n", 2, 0)}, 0, 50, false},
	} {
		if _, ok := DetectSpeedDrop(c.history, result("n", 5, c.latest), c.threshold); ok != c.want {
			t.Errorf("%s: got %v", name, ok)
		}
	}

	// A lasting change becomes the new normal after enough tests.
	var long []SpeedTestResult
	for i := range 30 {
		mbps := 1000.0
		if i >= 20 {
			mbps = 100
		}
		long = append(long, result("n", i, mbps))
	}
	if drop, ok := DetectSpeedDrop(long, result("n", 30, 95), 50); ok {
		t.Errorf("compared with the distant past: %+v", drop)
	}
}
