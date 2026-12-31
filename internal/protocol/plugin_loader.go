package protocol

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
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// This file connects external plugins: separate processes that implement a protocol
// and are described by JSON manifests in plugins.d. The panel calls them over local
// HTTP; docs/plugin-sdk.md documents the contract.
//
// Plugins receive user credentials and server keys, so requests must never leave the
// machine. Four measures ensure that: only literal loopback addresses and Unix sockets
// are accepted, the connection always goes to that address, proxies from the
// environment are ignored, and redirects are not followed.

const (
	pluginTimeout      = 5 * time.Second
	maxPluginManifest  = 64 << 10
	maxPluginResponse  = 4 << 20
	maxPluginErrorText = 300

	jsonSchemaDraft = "https://json-schema.org/draft/2020-12/schema"

	// pluginCodeUnsupportedFormat is the error code that maps to ErrUnsupportedFormat.
	pluginCodeUnsupportedFormat = "unsupported_format"
)

// pluginTokenEnv limits which variables a manifest may name. Otherwise a manifest could
// have the panel send an unrelated secret, such as the database URL, to a plugin.
var pluginTokenEnv = regexp.MustCompile(`^ORBITA_PLUGIN_[A-Z0-9_]+$`)

// PluginManifest is the content of a plugins.d/*.json file.
type PluginManifest struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	// Endpoint is http://<loopback IP>:<port>[/path] or unix:///<absolute path>.
	Endpoint string `json:"endpoint"`
	// AuthTokenEnv optionally names an environment variable ORBITA_PLUGIN_*, whose value
	// is sent as a bearer token.
	AuthTokenEnv string `json:"auth_token_env,omitempty"`
}

// ExternalPluginLoader registers the plugins described in a directory.
type ExternalPluginLoader struct {
	// Dir is the directory with the manifests. If it does not exist, there are none.
	Dir string
	// Getenv reads the authentication tokens; nil means os.Getenv.
	Getenv func(string) string
}

// Load registers a driver for each manifest, in the order of the file names, and
// returns the registered IDs. A broken plugin does not prevent others from loading:
// the error joins all failures, and the IDs are valid even if it is not nil. Plugins
// cannot replace drivers that are already registered.
func (l ExternalPluginLoader) Load(ctx context.Context, registry *Registry) ([]string, error) {
	entries, err := os.ReadDir(l.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read plugin directory: %w", err)
	}
	var ids []string
	var failures []error
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		driver, err := l.open(ctx, filepath.Join(l.Dir, entry.Name()))
		if err == nil {
			err = registry.Register(driver)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("plugin manifest %s: %w", entry.Name(), err))
			continue
		}
		ids = append(ids, driver.ID())
	}
	return ids, errors.Join(failures...)
}

// open reads a manifest and fetches the schema of its plugin.
func (l ExternalPluginLoader) open(ctx context.Context, file string) (*externalPlugin, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := readLimited(f, maxPluginManifest)
	if err != nil {
		return nil, err
	}
	var m PluginManifest
	if err := decodeStrict(data, &m); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if !driverIDPattern.MatchString(m.ID) {
		return nil, fmt.Errorf("id: %q must match %s", m.ID, driverIDPattern)
	}
	if strings.TrimSpace(m.DisplayName) == "" || strings.ContainsFunc(m.DisplayName, unicode.IsControl) {
		return nil, errors.New("display_name: must be printable and not empty")
	}
	p := &externalPlugin{manifest: m}
	if p.base, p.client, err = pluginClient(m.Endpoint); err != nil {
		return nil, fmt.Errorf("endpoint: %w", err)
	}
	if m.AuthTokenEnv != "" {
		if !pluginTokenEnv.MatchString(m.AuthTokenEnv) {
			return nil, fmt.Errorf("auth_token_env: must match %s", pluginTokenEnv)
		}
		getenv := l.Getenv
		if getenv == nil {
			getenv = os.Getenv
		}
		// Falling back to unauthenticated requests would hide the misconfiguration.
		if p.token = getenv(m.AuthTokenEnv); p.token == "" {
			return nil, fmt.Errorf("auth_token_env: environment variable %s is not set", m.AuthTokenEnv)
		}
	}
	if err := p.fetchSchema(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// pluginClient validates an endpoint and returns its base URL and an HTTP client that
// can connect to nothing else.
func pluginClient(endpoint string) (string, *http.Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", nil, errors.New("must be a plain http:// or unix:// URL")
	}
	var network, address, base string
	switch u.Scheme {
	case "http":
		if !isLoopbackIP(u.Hostname()) {
			return "", nil, fmt.Errorf(
				"host %q is not a loopback IP address such as 127.0.0.1; remote plugins are not allowed", u.Hostname())
		}
		if u.Port() == "" {
			return "", nil, errors.New("port is missing")
		}
		network, address = "tcp", net.JoinHostPort(u.Hostname(), u.Port())
		base = strings.TrimRight(u.String(), "/")
	case "unix":
		if u.Host != "" || !path.IsAbs(u.Path) {
			return "", nil, errors.New("a Unix socket needs an absolute path, as in unix:///run/orbita/plugin.sock")
		}
		network, address = "unix", u.Path
		base = "http://plugin" // only fills the Host header
	default:
		return "", nil, fmt.Errorf("scheme %q is not supported, use http or unix", u.Scheme)
	}
	dialer := &net.Dialer{Timeout: pluginTimeout}
	return base, &http.Client{
		Timeout: pluginTimeout,
		Transport: &http.Transport{
			Proxy: nil, // explicitly ignore HTTP_PROXY
			// Ignoring the requested address pins every connection to the checked one.
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, address)
			},
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     30 * time.Second,
		},
		// The redirect itself is returned as the response and fails the status check.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// readLimited reads everything, but fails instead of truncating longer input.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}

// externalPlugin is the ProtocolDriver in front of a plugin process. It is immutable
// after loading and thus safe for concurrent use.
type externalPlugin struct {
	detachedRuntime
	manifest PluginManifest
	base     string
	client   *http.Client
	token    string // secret, never log it
	schema   []byte
}

var _ ProtocolDriver = (*externalPlugin)(nil)

// ID implements ProtocolDriver.
func (p *externalPlugin) ID() string { return p.manifest.ID }

// DisplayName implements ProtocolDriver.
func (p *externalPlugin) DisplayName() string { return p.manifest.DisplayName }

// RuntimeKind implements ProtocolDriver.
func (p *externalPlugin) RuntimeKind() RuntimeKind { return RuntimeExternalPlugin }

// SettingsJSONSchema implements ProtocolDriver. The schema is fetched once on loading,
// so that listing the protocols does not depend on the plugin being up.
func (p *externalPlugin) SettingsJSONSchema() []byte { return bytes.Clone(p.schema) }

func (p *externalPlugin) fetchSchema(ctx context.Context) error {
	var raw json.RawMessage
	if err := p.call(ctx, http.MethodGet, "/schema", nil, &raw); err != nil {
		return err
	}
	var head struct {
		Schema string `json:"$schema"`
		Type   string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil || head.Schema != jsonSchemaDraft || head.Type != "object" {
		return fmt.Errorf("/schema: must return a JSON Schema of type object with $schema %q", jsonSchemaDraft)
	}
	p.schema = raw
	return nil
}

// pluginError is the body of every response other than 200.
type pluginError struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call sends a request and decodes the JSON response into out.
func (p *externalPlugin) call(ctx context.Context, method, route string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+route, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("plugin request: %w", err)
	}
	defer resp.Body.Close()
	data, err := readLimited(resp.Body, maxPluginResponse)
	if err != nil {
		return fmt.Errorf("%s: read response: %w", route, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e pluginError
		_ = json.Unmarshal(data, &e) // the status alone is enough for an error
		if e.Code == pluginCodeUnsupportedFormat {
			return ErrUnsupportedFormat
		}
		return fmt.Errorf("%s: status %d: %s", route, resp.StatusCode, cleanPluginText(e.Error))
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s: invalid JSON response: %w", route, err)
	}
	return nil
}

// cleanPluginText makes a message of a plugin safe to log and to show to admins.
func cleanPluginText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if runes := []rune(s); len(runes) > maxPluginErrorText {
		s = string(runes[:maxPluginErrorText]) + "..."
	}
	if strings.TrimSpace(s) == "" {
		return "no details given"
	}
	return s
}

// check validates an inbound locally and then by the plugin. The returned inbound has
// no database IDs, because a plugin could copy them into client configs.
func (p *externalPlugin) check(in Inbound) (Inbound, error) {
	switch {
	case in.Protocol != "" && in.Protocol != p.manifest.ID:
		return in, fmt.Errorf("%s: protocol: got %q", p.manifest.ID, in.Protocol)
	case strings.TrimSpace(in.Tag) == "":
		return in, fmt.Errorf("%s: tag: must not be empty", p.manifest.ID)
	case !validPort(in.ListenPort):
		return in, fmt.Errorf("%s: listen_port: %d is not in 1-65535", p.manifest.ID, in.ListenPort)
	}
	in.ID, in.NodeID, in.Protocol = "", "", p.manifest.ID
	var result struct {
		Valid bool   `json:"valid"`
		Error string `json:"error"`
	}
	request := map[string]any{"inbound": in}
	if err := p.call(context.Background(), http.MethodPost, "/validate", request, &result); err != nil {
		return in, fmt.Errorf("%s: %w", p.manifest.ID, err)
	}
	if !result.Valid {
		return in, fmt.Errorf("%s: %s", p.manifest.ID, cleanPluginText(result.Error))
	}
	return in, nil
}

// ValidateInbound implements ProtocolDriver. It fails if the plugin is unreachable.
func (p *externalPlugin) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("%s: %w", p.manifest.ID, err)
	}
	_, err = p.check(in)
	return err
}

// pluginUser is a user as sent to plugins. Email is present only in server requests.
type pluginUser struct {
	Email    string `json:"email,omitempty"`
	UUID     string `json:"uuid"`
	Password string `json:"password,omitempty"`
}

// RenderServerConfig implements ProtocolDriver. Users are sent sorted, so that the
// output of a deterministic plugin does not depend on their order.
func (p *externalPlugin) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	in, err := p.check(in)
	if err != nil {
		return nil, err
	}
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.manifest.ID, err)
	}
	list := make([]pluginUser, 0, len(sorted))
	for _, u := range sorted {
		list = append(list, pluginUser{u.Email, u.UUID, u.Password})
	}
	var result struct {
		Config json.RawMessage `json:"config"`
	}
	request := map[string]any{"inbound": in, "users": list}
	if err := p.call(context.Background(), http.MethodPost, "/render-server", request, &result); err != nil {
		return nil, fmt.Errorf("%s: %w", p.manifest.ID, err)
	}
	// A string holds a config in another format than JSON, such as TOML.
	var text string
	if json.Unmarshal(result.Config, &text) == nil && text != "" {
		return []byte(text), nil
	}
	if bytes.HasPrefix(result.Config, []byte("{")) || bytes.HasPrefix(result.Config, []byte("[")) {
		return result.Config, nil
	}
	return nil, fmt.Errorf("%s: /render-server returned no config", p.manifest.ID)
}

// RenderClient implements ProtocolDriver. The tag is always chosen here: a plugin that
// used the relay prefix would change the behavior of the client-side balancer.
func (p *externalPlugin) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if _, err := checkClientHost(host); err != nil {
		return nil, fmt.Errorf("%s: %w", p.manifest.ID, err)
	}
	in, err := p.check(host.Inbound)
	if err != nil {
		return nil, err
	}
	tag := clientTag(host)
	request := map[string]any{
		"host": map[string]any{
			"name": DisplayName(host.Name), "tag": tag, "domain": host.Domain, "port": host.Port,
			"is_whitelist_relay": host.IsWhitelistRelay, "inbound": in,
		},
		"user":   pluginUser{UUID: user.UUID, Password: user.Password},
		"format": format,
	}
	var result struct {
		JSON   map[string]any `json:"json"`
		URI    string         `json:"uri"`
		Config string         `json:"config"`
	}
	if err := p.call(context.Background(), http.MethodPost, "/render-client", request, &result); err != nil {
		return nil, fmt.Errorf("%s: %w", p.manifest.ID, err)
	}
	wantURI, wantConfig := format == SubFormatURI, format == SubFormatWGConf
	if (result.URI != "") != wantURI || (result.Config != "") != wantConfig || (result.JSON != nil) != (!wantURI && !wantConfig) {
		return nil, fmt.Errorf("%s: /render-client must return exactly the field that belongs to the format %q", p.manifest.ID, format)
	}
	// Links are later joined with line breaks, so one inside could add foreign entries.
	if strings.ContainsFunc(result.URI, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return nil, fmt.Errorf("%s: /render-client returned a link with spaces or control characters", p.manifest.ID)
	}
	out := &ClientOutbound{Format: format, Protocol: p.manifest.ID, Tag: tag, URI: result.URI, Config: result.Config}
	if result.JSON != nil {
		result.JSON["tag"] = tag
		if out.JSON, err = json.Marshal(result.JSON); err != nil {
			return nil, err
		}
	}
	return out, nil
}
