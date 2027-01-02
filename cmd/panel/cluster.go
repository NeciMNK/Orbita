package main

// This file implements "panel cluster status". It asks the panel that runs on this
// machine, using the same environment variables, and falls back to the local
// configuration if there is no answer.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"text/tabwriter"
	"time"

	"github.com/NeciMNK/orbita/internal/api"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/config"
)

const (
	statusTimeout    = 10 * time.Second
	maxStatusPayload = 1 << 20
)

// clusterStatus prints the masters of the cluster. Without a reachable panel it prints
// what is known locally together with the reason, which is no error: the command is most
// useful while something is down.
func clusterStatus(ctx context.Context, out io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	masters, err := queryMasters(ctx, cfg)
	if err != nil {
		_, err = fmt.Fprintf(out, "Local master: %s, priority %d, role unknown\nCluster state unavailable: %v\n",
			cfg.NodeName, cfg.MasterPriority, err)
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tROLE\tPRIORITY\tHEALTHY\tLAG\tLAST HEARTBEAT")
	for _, m := range masters {
		seen := "never"
		if m.LastHeartbeatAt != nil {
			seen = m.LastHeartbeatAt.Format(time.RFC3339)
		}
		fmt.Fprintf(table, "%s\t%s\t%d\t%t\t%d ms\t%s\n", m.Name, m.Role, m.Priority, m.Healthy, m.ReplicationLagMs, seen)
	}
	return table.Flush()
}

// localPanelURL returns the URL of the panel on this machine. A wildcard listen address
// cannot be dialed, so it becomes loopback.
func localPanelURL(listenAddr, basePath string) (string, error) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + basePath + "/api/v1", nil
}

// queryMasters logs in as the initial owner, reads the masters and logs out again. The
// API has no anonymous access to the cluster state.
func queryMasters(ctx context.Context, cfg config.Config) ([]cluster.MasterNode, error) {
	if cfg.AdminPass == "" {
		return nil, errors.New("ORBITA_ADMIN_PASS is not set")
	}
	base, err := localPanelURL(cfg.PanelListenAddr, api.StoredPanelPath(cfg.DataDir))
	if err != nil {
		return nil, err
	}
	credentials := map[string]string{"username": cfg.AdminUser, "password": cfg.AdminPass}
	if cfg.AdminUser == "" {
		credentials["username"] = defaultAdminUser
	}
	// The same precedence as at login: a secret enabled in the panel replaces the configured one.
	secret := api.StoredTOTPSecret(cfg.DataDir, credentials["username"])
	if secret == "" {
		secret = cfg.AdminTOTPSecret
	}
	if secret != "" {
		if credentials["totp_code"], err = auth.TOTPCode(secret, time.Now()); err != nil {
			return nil, errors.New("the TOTP secret of the admin is invalid")
		}
	}

	// Cookies are passed on by hand, because a cookie jar withholds Secure cookies from
	// this plain HTTP connection within the machine.
	var cookies []*http.Cookie
	call := func(method, path string, in, out any) error {
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
			if c.Name == (auth.Cookies{Insecure: cfg.InsecureCookies}).CSRFName() {
				req.Header.Set(auth.CSRFHeader, c.Value)
			}
		}
		resp, err := http.DefaultTransport.RoundTrip(req) // follows no redirects, which could leak the password
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s %s: the panel answered %s", method, path, resp.Status)
		}
		if len(cookies) == 0 {
			cookies = resp.Cookies()
		}
		return json.NewDecoder(io.LimitReader(resp.Body, maxStatusPayload)).Decode(out)
	}
	if err := call(http.MethodPost, "/auth/login", credentials, new(any)); err != nil {
		return nil, err
	}
	// End the session even if the query fails. A failed logout does no harm, as sessions
	// expire by themselves.
	defer func() { _ = call(http.MethodPost, "/auth/logout", struct{}{}, new(any)) }()
	var masters []cluster.MasterNode
	if err := call(http.MethodGet, "/cluster/masters", nil, &masters); err != nil {
		return nil, err
	}
	return masters, nil
}
