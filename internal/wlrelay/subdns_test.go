package wlrelay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSubProber struct {
	mu   sync.Mutex
	down map[string]bool
}

func (p *fakeSubProber) ProbeSub(_ context.Context, _ string, ip netip.Addr) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down[ip.String()] {
		return errProbe
	}
	return nil
}

type fakeRecords struct {
	calls []string
	err   error
}

func (f *fakeRecords) ReplaceARecords(ctx context.Context, _, _ string, ips []netip.Addr) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("the update has no deadline")
	}
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, fmt.Sprint(ips))
	return nil
}

func addrs(texts ...string) []netip.Addr {
	var out []netip.Addr
	for _, text := range texts {
		out = append(out, netip.MustParseAddr(text))
	}
	return out
}

func TestSubDNSFailover(t *testing.T) {
	prober, records, notifier := &fakeSubProber{down: map[string]bool{}}, &fakeRecords{}, &fakePorts{}
	c, err := NewSubDNS(SubDNSOptions{
		Domain: "sub.example.com", ZoneID: strings.Repeat("a", 32), DNS: records, Prober: prober, Notifier: notifier,
		Masters: addrs("8.8.8.1", "8.8.8.2"), Edges: addrs("9.9.9.1", "9.9.9.2"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }
	rounds := func(n int, want ...string) {
		t.Helper()
		for range n {
			now = now.Add(time.Second)
			c.RunOnce(context.Background())
		}
		if !slices.Equal(records.calls, want) {
			t.Errorf("got updates %v, want %v", records.calls, want)
		}
		records.calls = nil
	}
	rounds(3, "[8.8.8.1 8.8.8.2]") // once, and without edge nodes
	prober.down["8.8.8.1"], prober.down["9.9.9.2"] = true, true
	rounds(2)
	rounds(1, "[8.8.8.2]") // still no edge node while a master works
	prober.down["8.8.8.2"] = true
	rounds(2)
	records.err = errors.New("API is down")
	rounds(1)
	records.err = nil
	rounds(1, "[9.9.9.1]") // repeated, and only the healthy edge node
	prober.down["9.9.9.1"] = true
	rounds(4) // nothing works: keep the records
	delete(prober.down, "8.8.8.2")
	rounds(1)
	rounds(1, "[8.8.8.2]")
	now = now.Add(subDNSRefresh)
	rounds(1, "[8.8.8.2]") // repairs foreign changes
	if len(notifier.sent) != 2 || notifier.sent[0].Event != EventSubDNSEdge || notifier.sent[1].Event != EventSubDNSMaster {
		t.Errorf("unexpected notifications: %+v", notifier.sent)
	}
}

func TestSubDNSRejects(t *testing.T) {
	valid := SubDNSOptions{Domain: "sub.example.com", ZoneID: strings.Repeat("a", 32), DNS: &fakeRecords{},
		Masters: addrs("8.8.8.1"), Edges: addrs("9.9.9.1")}
	for name, change := range map[string]func(*SubDNSOptions){
		"no provider": func(o *SubDNSOptions) { o.DNS = nil }, "domain": func(o *SubDNSOptions) { o.Domain = "x" },
		"zone": func(o *SubDNSOptions) { o.ZoneID = "../x" }, "no edge": func(o *SubDNSOptions) { o.Edges = nil },
		"private": func(o *SubDNSOptions) { o.Edges = addrs("10.0.0.1") }, "twice": func(o *SubDNSOptions) { o.Edges = o.Masters },
	} {
		opts := valid
		change(&opts)
		if _, err := NewSubDNS(opts); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// TestReplaceARecords checks that new records are created before old ones are removed.
func TestReplaceARecords(t *testing.T) {
	id := func(c string) string { return strings.Repeat(c, 32) }
	var calls []string
	c := newCloudflareTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := any(map[string]any{})
		switch r.Method {
		case http.MethodGet:
			result = []cloudflareRecord{
				{ID: id("1"), Type: "A", Name: "sub.example.com", Content: "8.8.8.1", Proxied: true},
				{ID: id("2"), Type: "A", Name: "sub.example.com", Content: "9.9.9.1"},
				{ID: id("3"), Type: "A", Name: "other.example.com", Content: "9.9.9.1"},
			}
		case http.MethodPost:
			var record cloudflareRecord
			_ = json.NewDecoder(r.Body).Decode(&record)
			calls = append(calls, "POST "+record.Content)
		default:
			calls = append(calls, r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
	}))
	if err := c.ReplaceARecords(context.Background(), id("a"), "sub.example.com", addrs("8.8.8.1", "8.8.8.2")); err != nil {
		t.Fatal(err)
	}
	if want := []string{"POST 8.8.8.2", "DELETE " + id("2")}; !slices.Equal(calls, want) {
		t.Errorf("got %v, want %v", calls, want)
	}
	if err := c.ReplaceARecords(context.Background(), id("a"), "sub.example.com", nil); err == nil {
		t.Error("removing all addresses was accepted")
	}
}

// TestCloudflareStalls checks that an API that never answers cannot block the control loop.
func TestCloudflareStalls(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	c, err := NewCloudflare("token", &http.Client{Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if c.client.Timeout != cloudflareTimeout {
		t.Errorf("timeout is %v", c.client.Timeout)
	}
	c.baseURL = server.URL
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.ReplaceARecords(ctx, strings.Repeat("a", 32), "sub.example.com", addrs("8.8.8.1")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}
