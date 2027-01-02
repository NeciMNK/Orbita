package main

// This file is the side of a master that joins the cluster of another panel.
//
// Data flow: "panel cluster join <url>", which install.sh runs before the first start,
// exchanges a one-time token for the state, the cluster CA and a credential, and writes them
// into the data directory. From then on the panel, or "panel cluster heartbeat" on a witness,
// reports to the other panel and copies its view of the cluster.

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/NeciMNK/orbita/internal/api"
	"github.com/NeciMNK/orbita/internal/atomicfile"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/config"
	"github.com/NeciMNK/orbita/internal/pki"
)

const (
	membershipFile = "cluster.json"
	joinTokenEnv   = "ORBITA_JOIN_TOKEN"

	joinTimeout = time.Minute
	maxSnapshot = 1 << 30
	// Several heartbeats fit into a lease, so that a single lost one has no effect.
	heartbeatInterval = cluster.DefaultLeaseTTL / 5
	heartbeatTimeout  = cluster.DefaultLeaseTTL / 2
)

// membership is the content of cluster.json. The credential allows nothing but heartbeats.
type membership struct {
	LeaderURL  string `json:"leader_url"`
	MasterID   string `json:"master_id"`
	Credential string `json:"credential"`
}

// loadMembership returns nil if this panel has not joined another one.
func loadMembership(dir string) (*membership, error) {
	data, err := os.ReadFile(filepath.Join(dir, membershipFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	m := &membership{}
	if err == nil {
		err = json.Unmarshal(data, m)
	}
	if err == nil && (m.LeaderURL == "" || m.MasterID == "" || m.Credential == "") {
		err = errors.New("the content is incomplete")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", membershipFile, err)
	}
	return m, nil
}

// clusterJoin implements "panel cluster join <url>". It prints the node endpoints of the other
// masters, which install.sh adds to the configuration.
func clusterJoin(ctx context.Context, leaderURL string, out io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	token := os.Getenv(joinTokenEnv)
	if token == "" {
		return errors.New(joinTokenEnv + " is not set")
	}
	endpoints, err := join(ctx, leaderURL, token, cfg.DataDir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, strings.Join(endpoints, ","))
	return err
}

func join(ctx context.Context, leaderURL, token, dir string) ([]string, error) {
	leaderURL = strings.TrimRight(leaderURL, "/")
	if err := checkLeaderURL(leaderURL); err != nil {
		return nil, err
	}
	// Checked before the token is used up. Nothing is ever overwritten: nodes that joined with
	// an existing CA could not be recovered.
	if err := os.MkdirAll(filepath.Join(dir, "pki"), 0o700); err != nil {
		return nil, err
	}
	for _, name := range []string{"state.json", membershipFile, "pki/ca.crt", "pki/ca.key"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s already contains data of a panel (%s); move it away first", dir, name)
		}
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, joinTimeout)
	defer cancel()
	var resp api.MasterJoinResponse
	req := api.MasterJoinRequest{Token: token, PublicKey: key.PublicKey().Bytes()}
	if err := callLeader(ctx, leaderURL+"/api/v1/masters/join", req, &resp); err != nil {
		return nil, fmt.Errorf("join the cluster: %w", err)
	}
	if resp.Master.ID == "" || resp.Credential == "" {
		return nil, errors.New("join the cluster: the answer is incomplete")
	}
	if resp.Master.Role != cluster.RoleWitness {
		if err := writeSnapshot(dir, key, resp); err != nil {
			return nil, err
		}
	}
	// Last, as this file is what makes the panel a member.
	data, err := json.Marshal(membership{LeaderURL: leaderURL, MasterID: resp.Master.ID, Credential: resp.Credential})
	if err == nil {
		err = atomicfile.Write(filepath.Join(dir, membershipFile), data, 0o600)
	}
	return resp.MasterEndpoints, err
}

// writeSnapshot checks the received state and CA completely before it stores either.
func writeSnapshot(dir string, key *ecdh.PrivateKey, resp api.MasterJoinResponse) error {
	if err := api.CheckState(resp.State); err != nil {
		return fmt.Errorf("the received state cannot be used: %w", err)
	}
	caKey, err := pki.Open(key, resp.CAKeySealed)
	if err != nil {
		return fmt.Errorf("decrypt the cluster CA: %w", err)
	}
	if _, err := pki.ParseCA([]byte(resp.CACertPEM), caKey); err != nil {
		return err
	}
	return errors.Join(
		atomicfile.Write(filepath.Join(dir, "pki", "ca.key"), caKey, 0o600),
		atomicfile.Write(filepath.Join(dir, "pki", "ca.crt"), []byte(resp.CACertPEM), 0o644),
		atomicfile.Write(filepath.Join(dir, "state.json"), resp.State, 0o600),
	)
}

var leaderPathPattern = regexp.MustCompile(`^(/[A-Za-z0-9_-]{1,64})?$`)

// checkLeaderURL requires HTTPS, because the answer contains credentials. Plain HTTP is allowed
// only within the machine. The path is the base path of that panel, if it has one.
func checkLeaderURL(text string) error {
	u, err := url.Parse(text)
	if err == nil && u.Host != "" && u.User == nil && leaderPathPattern.MatchString(u.EscapedPath()) && u.RawQuery == "" && u.Fragment == "" {
		if ip := net.ParseIP(u.Hostname()); u.Scheme == "https" || u.Scheme == "http" && ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return errors.New("the URL of the panel must look like https://panel.example.com")
}

// callLeader sends a JSON request to the panel that manages the cluster.
func callLeader(ctx context.Context, address string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultTransport.RoundTrip(req) // follows no redirects, which could leak the token
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var reason struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, maxStatusPayload)).Decode(&reason) // a proxy may answer with HTML
		return fmt.Errorf("the panel answered %s: %q", resp.Status, reason.Error)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxSnapshot)).Decode(out)
}

// member reports to the panel that manages the cluster.
type member struct {
	membership
	logger *slog.Logger
	// lastContact is the Unix time of the latest successful heartbeat.
	lastContact atomic.Int64
}

func newMember(m membership, logger *slog.Logger) *member {
	out := &member{membership: m, logger: logger}
	out.lastContact.Store(time.Now().Unix()) // the other panel gets the benefit of the doubt at the start
	return out
}

// inContact reports whether the other panel is alive, as far as this one can tell.
func (m *member) inContact() bool {
	return time.Since(time.Unix(m.lastContact.Load(), 0)) < cluster.DefaultLeaseTTL
}

// run sends heartbeats until ctx ends and passes each answer to update.
func (m *member) run(ctx context.Context, update func([]cluster.MasterNode)) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	failing := false
	for {
		masters, err := m.beat(ctx)
		switch {
		case err == nil:
			m.lastContact.Store(time.Now().Unix())
			update(masters)
			if failing {
				m.logger.Info("the cluster is reachable again", "url", m.LeaderURL)
			}
		case !failing && ctx.Err() == nil: // once, and not again with every attempt
			m.logger.Error("heartbeat to the cluster failed, will retry", "url", m.LeaderURL, "error", err)
		}
		failing = err != nil
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func (m *member) beat(ctx context.Context) ([]cluster.MasterNode, error) {
	ctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()
	var masters []cluster.MasterNode
	err := callLeader(ctx, m.LeaderURL+"/api/v1/masters/heartbeat",
		api.MasterHeartbeatRequest{MasterID: m.MasterID, Credential: m.Credential}, &masters)
	return masters, err
}

// clusterHeartbeat implements "panel cluster heartbeat", the only task of Orbita on a witness.
func clusterHeartbeat(ctx context.Context, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	joined, err := loadMembership(cfg.DataDir)
	if err != nil {
		return err
	}
	if joined == nil {
		return errors.New("this server has not joined a cluster")
	}
	newMember(*joined, logger).run(ctx, func([]cluster.MasterNode) {})
	return nil
}
