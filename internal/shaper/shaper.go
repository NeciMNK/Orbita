// Package shaper implements speed limits and the evaluation of speed tests
// (spec/features/routing-and-shaping.md, section 6).
//
// Data flow: a Plan with the clients of a node and their tiers is turned into tc
// commands by Commands, and Apply runs them through a Runner on the node. The clients come
// from UserPlanner, which joins the limits of users (UserLimits) with their current addresses.
// Speed test results are compared with their history by DetectSpeedDrop.
//
// Boundaries: users are only IDs here, and the node protocol is unknown. Shaping needs Linux
// with tc (iproute2) and root privileges; everything except ExecRunner is portable.
package shaper

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NeciMNK/orbita/internal/ports"
)

const (
	// MaxMbps is the highest accepted rate, 100 Gbit/s.
	MaxMbps = 100_000

	maxNameLength = 64

	// HTB class numbers are 16-bit and hexadecimal. Class 1 is the root of the tree and
	// 0xffff the default for traffic of nobody in particular.
	rootMinor    = 1
	firstMinor   = 2
	defaultMinor = 0xffff
	// firstPolicer keeps the policers, which are numbered per network namespace, away from the
	// low numbers that the kernel gives to others.
	firstPolicer = 0x10000
)

// SpeedTier is a speed limit that can be assigned to users.
type SpeedTier struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	MinMbps int    `json:"min_mbps"` // guaranteed when the link is busy; 0 means none
	MaxMbps int    `json:"max_mbps"` // ceiling; 0 means unlimited
	// MonthlySurchargeCents is added per 30 days to the price of the plan of a user who has
	// this tier in addition to the plan. It is in the currency of the plan.
	MonthlySurchargeCents int64 `json:"monthly_surcharge_cents"`
}

// maxSurchargeCents equals billing.MaxAmountCents.
const maxSurchargeCents = 100_000_000_000

// Validate checks the name and the rates.
func (t SpeedTier) Validate() error {
	switch {
	case t.Name == "" || !utf8.ValidString(t.Name) || utf8.RuneCountInString(t.Name) > maxNameLength ||
		strings.TrimSpace(t.Name) != t.Name ||
		strings.ContainsFunc(t.Name, func(r rune) bool { return !unicode.IsPrint(r) }):
		return fmt.Errorf("name must be 1-%d printable characters without surrounding spaces", maxNameLength)
	case t.MinMbps < 0 || t.MinMbps > MaxMbps || t.MaxMbps < 0 || t.MaxMbps > MaxMbps:
		return fmt.Errorf("min_mbps and max_mbps must be between 0 and %d", MaxMbps)
	case t.MaxMbps > 0 && t.MinMbps > t.MaxMbps:
		return errors.New("min_mbps must not exceed max_mbps")
	case t.MonthlySurchargeCents < 0 || t.MonthlySurchargeCents > maxSurchargeCents:
		return fmt.Errorf("monthly_surcharge_cents must be between 0 and %d", int64(maxSurchargeCents))
	}
	return nil
}

// GroupSpeedLimit limits the total speed of all members of a group, such as a squad. The group
// always gets its guaranteed rate and may borrow unused capacity of the link up to the
// floating cap.
type GroupSpeedLimit struct {
	GroupID         string `json:"group_id"`
	GuaranteedMbps  int    `json:"guaranteed_mbps"`   // 0 means that nothing is reserved
	FloatingCapMbps int    `json:"floating_cap_mbps"` // at least 1
}

// Validate checks the rates.
func (g GroupSpeedLimit) Validate() error {
	switch {
	case g.FloatingCapMbps < 1 || g.FloatingCapMbps > MaxMbps:
		return fmt.Errorf("floating_cap_mbps must be between 1 and %d", MaxMbps)
	case g.GuaranteedMbps < 0 || g.GuaranteedMbps > g.FloatingCapMbps:
		return errors.New("guaranteed_mbps must be between 0 and floating_cap_mbps")
	}
	return nil
}

// Client is a shaped user on a node.
type Client struct {
	// Addresses are the current addresses of the user. All of them share one limit.
	Addresses []netip.Addr
	Tier      SpeedTier
	GroupID   string // of a GroupSpeedLimit in the plan; empty means no group
	// UploadMbps limits what the addresses send, together. 0 means unlimited.
	UploadMbps int
}

// Plan is the complete shaping of one network interface.
type Plan struct {
	Interface string
	LinkMbps  int // capacity of the interface
	Groups    []GroupSpeedLimit
	Clients   []Client
}

// interfacePattern follows the limits of Linux. It also excludes a leading dash, which
// tc could take for an option.
var interfacePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)

// validate checks everything that could produce a wrong or partial tree.
func (p Plan) validate() error {
	if !interfacePattern.MatchString(p.Interface) {
		return errors.New("shaper: invalid interface name")
	}
	if p.LinkMbps < 1 || p.LinkMbps > MaxMbps {
		return fmt.Errorf("shaper: link rate must be between 1 and %d Mbit/s", MaxMbps)
	}
	if len(p.Groups)+len(p.Clients) > defaultMinor-firstMinor {
		return errors.New("shaper: too many groups and clients for one interface")
	}
	groups := make(map[string]bool, len(p.Groups))
	for _, g := range p.Groups {
		if g.GroupID == "" || groups[g.GroupID] {
			return errors.New("shaper: group IDs must be unique and not empty")
		}
		if err := g.Validate(); err != nil {
			return fmt.Errorf("shaper: group %q: %w", g.GroupID, err)
		}
		groups[g.GroupID] = true
	}
	seen := make(map[netip.Addr]bool)
	for _, c := range p.Clients {
		if err := c.Tier.Validate(); err != nil {
			return fmt.Errorf("shaper: tier %q: %w", c.Tier.Name, err)
		}
		if c.UploadMbps < 0 || c.UploadMbps > MaxMbps {
			return fmt.Errorf("shaper: upload rate must be between 0 and %d Mbit/s", MaxMbps)
		}
		if c.GroupID != "" && !groups[c.GroupID] {
			return fmt.Errorf("shaper: unknown group %q", c.GroupID)
		}
		if len(c.Addresses) == 0 {
			return errors.New("shaper: client without an address")
		}
		for _, a := range c.Addresses {
			a = a.Unmap()
			// With one address in two classes only the first filter would count.
			if !a.IsValid() || a.Zone() != "" || seen[a] {
				return errors.New("shaper: client addresses must be valid and unique")
			}
			seen[a] = true
		}
	}
	return nil
}

// Commands returns the argument lists for tc that build the plan on an interface
// without a root qdisc. The tree is root -> group -> client, so a client can never
// exceed the limit of its group. Each client gets an fq_codel queue, which keeps a
// download from delaying the client's other connections.
//
// Clients are matched by destination address: tc can only shape what an interface
// sends, so the tree applies to downloads. Uploads arrive, which leaves only dropping what is
// too much: each client with an upload limit gets one policer that all its addresses share.
func Commands(p Plan) ([][]string, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	var out [][]string
	add := func(format string, args ...any) {
		out = append(out, strings.Fields(fmt.Sprintf(format, args...)))
	}
	class := func(parent, minor, rate, ceil int) {
		add("class add dev %s parent 1:%x classid 1:%x htb rate %dmbit ceil %dmbit", p.Interface, parent, minor, rate, ceil)
	}
	leaf := func(minor int) { add("qdisc add dev %s parent 1:%x fq_codel", p.Interface, minor) }

	add("qdisc add dev %s root handle 1: htb default %x", p.Interface, defaultMinor)
	add("class add dev %s parent 1: classid 1:%x htb rate %dmbit ceil %dmbit", p.Interface, rootMinor, p.LinkMbps, p.LinkMbps)
	// Without this class, connections of the node itself, such as SSH and the agent,
	// would bypass the tree. They may use the full rate, but nothing is reserved.
	class(rootMinor, defaultMinor, 1, p.LinkMbps)
	leaf(defaultMinor)

	minor := firstMinor
	groups := make(map[string]int, len(p.Groups))
	for _, g := range p.Groups {
		limit := min(g.FloatingCapMbps, p.LinkMbps)
		// As for clients, HTB does not accept a rate of 0.
		class(rootMinor, minor, min(max(g.GuaranteedMbps, 1), limit), limit)
		groups[g.GroupID] = minor
		minor++
	}
	for _, c := range p.Clients {
		parent := rootMinor
		if c.GroupID != "" {
			parent = groups[c.GroupID]
		}
		ceil := p.LinkMbps
		if c.Tier.MaxMbps > 0 {
			ceil = min(ceil, c.Tier.MaxMbps)
		}
		// HTB does not accept a rate of 0, so everybody is guaranteed at least 1 Mbit/s.
		class(parent, minor, min(max(c.Tier.MinMbps, 1), ceil), ceil)
		leaf(minor)
		for _, a := range c.Addresses {
			a = a.Unmap()
			// The kernel requires different priorities for filters of different protocols.
			if a.Is4() {
				add("filter add dev %s parent 1: protocol ip prio 1 u32 match ip dst %s/32 flowid 1:%x", p.Interface, a, minor)
			} else {
				add("filter add dev %s parent 1: protocol ipv6 prio 2 u32 match ip6 dst %s/128 flowid 1:%x", p.Interface, a, minor)
			}
		}
		minor++
	}
	if p.limitsUpload() {
		add("qdisc add dev %s handle ffff: ingress", p.Interface)
	}
	for i, c := range p.Clients {
		if c.UploadMbps == 0 {
			continue
		}
		// The index names the policer. The first filter creates it and the others refer to it:
		// without an index, every address would get the full rate.
		index := firstPolicer + i
		police := fmt.Sprintf("index %d rate %dmbit burst %d conform-exceed drop/ok", index, c.UploadMbps, policeBurst(c.UploadMbps))
		for _, a := range c.Addresses {
			a = a.Unmap()
			if a.Is4() {
				add("filter add dev %s parent ffff: protocol ip prio 1 u32 match ip src %s/32 flowid :1 action police %s", p.Interface, a, police)
			} else {
				add("filter add dev %s parent ffff: protocol ipv6 prio 2 u32 match ip6 src %s/128 flowid :1 action police %s", p.Interface, a, police)
			}
			police = fmt.Sprintf("index %d", index)
		}
	}
	return out, nil
}

func (p Plan) limitsUpload() bool {
	return slices.ContainsFunc(p.Clients, func(c Client) bool { return c.UploadMbps > 0 })
}

// policeBurst returns the bytes that may arrive at once: 50 ms at the full rate, but at least two
// of the 64 KiB packets into which the kernel merges received segments. A smaller burst would
// drop every such packet.
func policeBurst(mbps int) int { return max(mbps*bitsPerMbit/8/20, 128<<10) }

// Runner runs a program. Tests replace it with a fake.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) error
}

// BatchRunner is a Runner that can also run many tc commands in one process. Apply prefers it:
// with hundreds of users, one process per command would take seconds in which nobody is limited.
type BatchRunner interface {
	Runner
	RunBatch(ctx context.Context, commands [][]string) error
}

// ExecRunner runs programs directly, without a shell, so arguments are never
// interpreted.
type ExecRunner struct{}

// Run implements Runner. The error contains the output of the program.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) error {
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(output)))
	}
	return nil
}

// RunBatch implements BatchRunner. tc stops at the first command that fails.
func (ExecRunner) RunBatch(ctx context.Context, commands [][]string) error {
	var input strings.Builder
	for _, args := range commands {
		input.WriteString(strings.Join(args, " ") + "\n")
	}
	cmd := exec.CommandContext(ctx, "tc", "-batch", "-")
	cmd.Stdin = strings.NewReader(input.String())
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("tc -batch: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// clearUpload removes the policers. An error only means that there were none.
func clearUpload(ctx context.Context, runner Runner, iface string) {
	_ = runner.Run(ctx, "tc", "qdisc", "del", "dev", iface, "ingress")
}

// Clear removes the download shaping from an interface. It returns an error if there was none.
func Clear(ctx context.Context, runner Runner, iface string) error {
	if !interfacePattern.MatchString(iface) {
		return errors.New("shaper: invalid interface name")
	}
	return runner.Run(ctx, "tc", "qdisc", "del", "dev", iface, "root")
}

// Apply replaces the shaping of the interface by the plan. The caller must not run it
// concurrently for the same interface.
//
// State transitions: any -> unshaped -> shaped. If a command fails, the interface goes
// back to unshaped: a partial tree could leave users without any bandwidth.
func Apply(ctx context.Context, runner Runner, p Plan) error {
	commands, err := Commands(p) // validates before anything is touched
	if err != nil {
		return err
	}
	clearAll := func(ctx context.Context) error {
		if p.limitsUpload() { // otherwise an ingress qdisc is not ours
			clearUpload(ctx, runner, p.Interface)
		}
		return Clear(ctx, runner, p.Interface)
	}
	// Fails on an interface without shaping, which is the desired state anyway. A real
	// problem shows up in the next command.
	_ = clearAll(ctx)
	if err := runAll(ctx, runner, commands); err != nil {
		// The cleanup must also happen if ctx was canceled in the middle.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if clearErr := clearAll(cleanupCtx); clearErr != nil {
			err = errors.Join(err, fmt.Errorf("remove partial shaping: %w", clearErr))
		}
		return fmt.Errorf("shaper: apply: %w", err)
	}
	return nil
}

func runAll(ctx context.Context, runner Runner, commands [][]string) error {
	if batch, ok := runner.(BatchRunner); ok {
		return batch.RunBatch(ctx, commands)
	}
	for _, args := range commands {
		if err := runner.Run(ctx, "tc", args...); err != nil {
			return err
		}
	}
	return nil
}

// EventSpeedDrop is the event of the notification of a SpeedDrop.
const EventSpeedDrop = "speed_drop"

const (
	// DefaultDropPercent is the loss of download speed that counts as a drop.
	DefaultDropPercent = 50
	// MinSpeedHistory is the number of earlier results needed for a comparison.
	MinSpeedHistory = 3
	// maxSpeedHistory limits the comparison to the recent past, so that a permanent
	// change of the connection becomes the new normal.
	maxSpeedHistory = 10
)

// SpeedTestResult is one speed test of a node.
type SpeedTestResult struct {
	NodeID       string    `json:"node_id"`
	DownloadMbps float64   `json:"download_mbps"`
	UploadMbps   float64   `json:"upload_mbps"`
	LatencyMs    float64   `json:"latency_ms"`
	MeasuredAt   time.Time `json:"measured_at"`
}

// SpeedDrop describes a node that has become much slower.
type SpeedDrop struct {
	NodeID       string
	BaselineMbps float64 // usual download speed
	CurrentMbps  float64
	DropPercent  float64
	MeasuredAt   time.Time
}

// Notification returns the operator-facing event.
func (d SpeedDrop) Notification(nodeName string) ports.Notification {
	return ports.Notification{
		Event: EventSpeedDrop, Severity: ports.SeverityWarning, At: d.MeasuredAt,
		Message: fmt.Sprintf("Node %q downloads with %s Mbit/s, %.0f%% below its usual %s Mbit/s.",
			nodeName, formatMbps(d.CurrentMbps), d.DropPercent, formatMbps(d.BaselineMbps)),
	}
}

func formatMbps(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

// DetectSpeedDrop reports whether the latest result is at least dropPercent below the
// usual download speed. A dropPercent outside 1-100 selects DefaultDropPercent. The
// history may be in any order and contain other nodes and the latest result itself.
//
// The usual speed is the median and not the mean, so that one failed or lucky test does
// not distort it.
func DetectSpeedDrop(history []SpeedTestResult, latest SpeedTestResult, dropPercent float64) (SpeedDrop, bool) {
	if !(dropPercent >= 1 && dropPercent <= 100) { // also catches NaN
		dropPercent = DefaultDropPercent
	}
	earlier := make([]SpeedTestResult, 0, len(history))
	for _, r := range history {
		if r.NodeID == latest.NodeID && r.MeasuredAt.Before(latest.MeasuredAt) {
			earlier = append(earlier, r)
		}
	}
	if len(earlier) < MinSpeedHistory {
		return SpeedDrop{}, false
	}
	slices.SortFunc(earlier, func(a, b SpeedTestResult) int { return b.MeasuredAt.Compare(a.MeasuredAt) })
	earlier = earlier[:min(len(earlier), maxSpeedHistory)]
	slices.SortFunc(earlier, func(a, b SpeedTestResult) int { return cmp.Compare(a.DownloadMbps, b.DownloadMbps) })
	middle := len(earlier) / 2
	baseline := earlier[middle].DownloadMbps
	if len(earlier)%2 == 0 {
		baseline = (baseline + earlier[middle-1].DownloadMbps) / 2
	}
	if !(baseline > 0) {
		return SpeedDrop{}, false // nothing to lose, and the division below needs it
	}
	drop := (baseline - latest.DownloadMbps) / baseline * 100
	if !(drop >= dropPercent) {
		return SpeedDrop{}, false
	}
	return SpeedDrop{
		NodeID: latest.NodeID, BaselineMbps: baseline, CurrentMbps: latest.DownloadMbps,
		DropPercent: drop, MeasuredAt: latest.MeasuredAt,
	}, true
}
