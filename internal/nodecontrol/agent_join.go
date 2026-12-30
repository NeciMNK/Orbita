package nodecontrol

// This file enrolls a node (spec/node-protocol.md, section 4) and stores the
// resulting identity on disk.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/pki"
)

const (
	identityFile = "identity.json"
	stateFile    = "state.json"
	joinTimeout  = 30 * time.Second
)

// Identity is what a node keeps after joining. It contains the node's private
// key, so never log it.
type Identity struct {
	JoinResponse
	PrivateKeyPEM string `json:"private_key_pem"`
}

// Join generates a key pair and exchanges the token for a node certificate.
// masterURL is the public URL of the panel. client may be nil.
func Join(ctx context.Context, client *http.Client, masterURL, token, agentVersion string) (Identity, error) {
	base, err := parseMasterURL(masterURL)
	if err != nil {
		return Identity{}, err
	}
	key, keyPEM, err := pki.GenerateKey()
	if err != nil {
		return Identity{}, err
	}
	pubPEM, err := pki.EncodePublicKey(&key.PublicKey)
	if err != nil {
		return Identity{}, err
	}
	body, err := json.Marshal(JoinRequest{Token: token, PublicKeyPEM: string(pubPEM), AgentVersion: agentVersion})
	if err != nil {
		return Identity{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, joinTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+PathJoin, bytes.NewReader(body))
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if client == nil {
		client = &http.Client{}
	}
	noRedirects := *client
	// A redirect could carry the token to another host or to plain HTTP.
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirects.Do(req)
	if err != nil {
		return Identity{}, fmt.Errorf("join: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMessageBytes))
	if err != nil {
		return Identity{}, fmt.Errorf("join: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return Identity{}, fmt.Errorf("join: master answered %s: %s", resp.Status, truncate(string(data), maxErrorLength))
	}

	identity := Identity{PrivateKeyPEM: string(keyPEM)}
	if err := json.Unmarshal(data, &identity.JoinResponse); err != nil {
		return Identity{}, fmt.Errorf("join: invalid response: %w", err)
	}
	// Check now, while an admin is watching, and not at the first connection.
	if err := identity.validate(); err != nil {
		return Identity{}, fmt.Errorf("join: %w", err)
	}
	return identity, nil
}

// parseMasterURL requires HTTPS, because the response defines which CA the node
// trusts from then on: an attacker on the path could take over the node. Plain
// HTTP is allowed only within the machine, for development.
func parseMasterURL(text string) (string, error) {
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the master must be a URL such as https://panel.example.com")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return "", errors.New("the master URL must use https")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

func (id Identity) validate() error {
	if id.NodeID == "" {
		return errors.New("identity has no node ID")
	}
	_, err := pki.ClientTLSConfig([]byte(id.CAPEM), []byte(id.CertificatePEM), []byte(id.PrivateKeyPEM))
	return err
}

// SaveIdentity stores the identity in dir, replacing an earlier one. The saved
// desired state is dropped, because it belongs to the previous identity.
func SaveIdentity(dir string, id Identity) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, stateFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return writeJSONFile(filepath.Join(dir, identityFile), id)
}

// LoadIdentity reads the identity saved by SaveIdentity. The error matches
// fs.ErrNotExist if the node has not joined yet.
func LoadIdentity(dir string) (Identity, error) {
	data, err := os.ReadFile(filepath.Join(dir, identityFile))
	if err != nil {
		return Identity{}, err
	}
	var id Identity
	if err := json.Unmarshal(data, &id); err != nil {
		return Identity{}, fmt.Errorf("%s: %w", identityFile, err)
	}
	if err := id.validate(); err != nil {
		return Identity{}, fmt.Errorf("%s: %w", identityFile, err)
	}
	return id, nil
}

// writeJSONFile replaces a file atomically, so that a crash leaves either the old
// or the new content. The mode is 0600 (from os.CreateTemp), because all files
// of the agent contain secrets.
func writeJSONFile(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
