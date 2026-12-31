package acme

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	productionDirectory = "https://acme-v02.api.letsencrypt.org/directory"
	stagingDirectory    = "https://acme-staging-v02.api.letsencrypt.org/directory"

	acmeTimeout = 30 * time.Second // per request
	// pollTimeout bounds the wait for one authorization or order.
	pollTimeout  = 2 * time.Minute
	maxPollDelay = 30 * time.Second
	// cleanupTimeout covers all TXT records of an order. It also delays the shutdown of the
	// panel, so it must stay well below the stop timeout of the systemd unit.
	cleanupTimeout = 8 * time.Second

	badNonce = "urn:ietf:params:acme:error:badNonce"
)

// problem is an error document of the authority (RFC 8555, section 6.7).
type problem struct {
	Type        string `json:"type"`
	Detail      string `json:"detail"`
	Subproblems []struct {
		Detail     string     `json:"detail"`
		Identifier identifier `json:"identifier"`
	} `json:"subproblems"`

	status int
}

// Error implements error.
func (p *problem) Error() string {
	text := strings.TrimPrefix(p.Type, "urn:ietf:params:acme:error:")
	if text == "" {
		text = "error"
	}
	if p.status != 0 {
		text += fmt.Sprintf(" (HTTP status %d)", p.status)
	}
	if p.Detail != "" {
		text += ": " + p.Detail
	}
	for _, sub := range p.Subproblems {
		text += fmt.Sprintf("; %s: %s", sub.Identifier.Value, sub.Detail)
	}
	return text
}

type identifier struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type order struct {
	Status         string   `json:"status"`
	Authorizations []string `json:"authorizations"`
	Finalize       string   `json:"finalize"`
	Certificate    string   `json:"certificate"`
	Error          *problem `json:"error"`
}

type authorization struct {
	Status     string      `json:"status"`
	Identifier identifier  `json:"identifier"`
	Challenges []challenge `json:"challenges"`
}

type challenge struct {
	Type  string   `json:"type"`
	URL   string   `json:"url"`
	Token string   `json:"token"`
	Error *problem `json:"error"`
}

// client runs a single order. It is not safe for concurrent use.
type client struct {
	http         *http.Client
	directoryURL string
	key          *ecdsa.PrivateKey // account key
	pollInterval time.Duration
	logger       *slog.Logger

	directory struct {
		NewNonce   string `json:"newNonce"`
		NewAccount string `json:"newAccount"`
		NewOrder   string `json:"newOrder"`
	}
	kid   string // account URL; empty until register has succeeded
	nonce string // from the latest response; each may be used once
}

// solver publishes challenge records in one DNS zone.
type solver struct {
	provider DNSChallengeProvider
	zoneID   string
	delay    time.Duration // time for the records to reach all name servers
}

// issued is a verified certificate with its key.
type issued struct {
	chainPEM, keyPEM []byte
	leaf             *x509.Certificate
}

// obtain runs the whole flow of RFC 8555 for a new certificate.
func (c *client) obtain(ctx context.Context, domains []string, email string, dns solver) (issued, error) {
	if err := c.discover(ctx); err != nil {
		return issued{}, fmt.Errorf("read the ACME directory: %w", err)
	}
	if err := c.register(ctx, email); err != nil {
		return issued{}, fmt.Errorf("register the ACME account: %w", err)
	}
	identifiers := make([]identifier, len(domains))
	for i, domain := range domains {
		identifiers[i] = identifier{Type: "dns", Value: domain}
	}
	r, err := c.post(ctx, c.directory.NewOrder, map[string]any{"identifiers": identifiers})
	if err != nil {
		return issued{}, fmt.Errorf("create the order: %w", err)
	}
	var o order
	orderURL := r.header.Get("Location")
	if err := json.Unmarshal(r.body, &o); err != nil || orderURL == "" {
		return issued{}, errors.New("create the order: unexpected response")
	}
	if err := c.authorize(ctx, o.Authorizations, domains, dns); err != nil {
		return issued{}, err
	}
	// The order may lag behind its authorizations; finalizing it too early is an error.
	if _, err := c.waitOrder(ctx, orderURL, "ready", "valid"); err != nil {
		return issued{}, err
	}
	return c.finalize(ctx, orderURL, o.Finalize, domains)
}

// discover reads the URLs of the authority.
func (c *client) discover(ctx context.Context) error {
	r, err := c.do(ctx, http.MethodGet, c.directoryURL, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(r.body, &c.directory); err != nil {
		return errors.New("unexpected response")
	}
	if c.directory.NewNonce == "" || c.directory.NewAccount == "" || c.directory.NewOrder == "" {
		return errors.New("the directory is incomplete")
	}
	return nil
}

// register creates the account of the key. If it exists already, the authority returns it.
func (c *client) register(ctx context.Context, email string) error {
	account := map[string]any{"termsOfServiceAgreed": true}
	if email != "" {
		account["contact"] = []string{"mailto:" + email}
	}
	r, err := c.post(ctx, c.directory.NewAccount, account)
	if err != nil {
		return err
	}
	if c.kid = r.header.Get("Location"); c.kid == "" {
		return errors.New("the response contains no account URL")
	}
	return nil
}

// authorize proves the control over all domains and removes the TXT records again.
//
// All records are published before the first check. example.com and *.example.com share one
// record name: if the resolver of the authority cached the first value alone, the second
// check would fail until the TTL is over. It also means waiting only once.
func (c *client) authorize(ctx context.Context, urls, domains []string, dns solver) error {
	print, err := thumbprint(c.key)
	if err != nil {
		return err
	}
	var records []string
	// Deferred before the first record exists, so that none is left behind on any path. The
	// context is detached, because a timeout or shutdown is a reason to clean up as well.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		for _, id := range records {
			if err := dns.provider.CleanupTXT(cleanupCtx, dns.zoneID, id); err != nil {
				// Harmless for the certificate: the value is useless after the check.
				c.logger.Warn("could not remove an ACME challenge record", "record_id", id, "error", err)
			}
		}
	}()

	type pending struct{ authURL, challengeURL, domain string }
	var open []pending
	for _, authURL := range urls {
		r, err := c.post(ctx, authURL, nil)
		if err != nil {
			return fmt.Errorf("read an authorization: %w", err)
		}
		var auth authorization
		if err := json.Unmarshal(r.body, &auth); err != nil {
			return errors.New("read an authorization: unexpected response")
		}
		if auth.Status == "valid" {
			continue // proven recently
		}
		base := baseDomain(auth.Identifier.Value)
		// Never publish records under a name that nobody has asked for.
		if !slices.ContainsFunc(domains, func(domain string) bool { return baseDomain(domain) == base }) {
			return fmt.Errorf("the authority asks for the unexpected domain %q", base)
		}
		i := slices.IndexFunc(auth.Challenges, func(ch challenge) bool { return ch.Type == "dns-01" })
		if i < 0 {
			return fmt.Errorf("the authority offers no DNS-01 challenge for %s", base)
		}
		digest := sha256.Sum256([]byte(auth.Challenges[i].Token + "." + print))
		// Detached from cancellation (the provider has a timeout of its own): if the request were
		// cut off halfway, the record could exist without us knowing the ID to remove it.
		id, err := dns.provider.PresentTXT(context.WithoutCancel(ctx), dns.zoneID, challengePrefix+base, base64URL(digest[:]))
		if err != nil {
			return fmt.Errorf("create the TXT record for %s: %w", base, err)
		}
		records = append(records, id)
		open = append(open, pending{authURL, auth.Challenges[i].URL, base})
	}
	if len(open) == 0 {
		return nil
	}
	if err := sleep(ctx, dns.delay); err != nil {
		return err
	}
	for _, p := range open {
		// The empty object means "ready"; an empty payload would only read the challenge.
		if _, err := c.post(ctx, p.challengeURL, struct{}{}); err != nil {
			return fmt.Errorf("start the check of %s: %w", p.domain, err)
		}
	}
	for _, p := range open {
		_, err := poll(ctx, c, p.authURL, func(auth authorization) (bool, error) {
			switch auth.Status {
			case "valid":
				return true, nil
			case "pending":
				return false, nil
			}
			for _, ch := range auth.Challenges {
				if ch.Error != nil {
					return false, ch.Error
				}
			}
			return false, fmt.Errorf("the authorization is %q", auth.Status)
		})
		if err != nil {
			return fmt.Errorf("check of %s: %w", p.domain, err)
		}
	}
	return nil
}

// waitOrder polls an order until it has one of the wanted states.
func (c *client) waitOrder(ctx context.Context, url string, want ...string) (order, error) {
	o, err := poll(ctx, c, url, func(o order) (bool, error) {
		switch {
		case slices.Contains(want, o.Status):
			return true, nil
		case o.Error != nil:
			return false, o.Error
		case o.Status == "invalid":
			return false, errors.New("the authority has rejected it")
		}
		return false, nil
	})
	if err != nil {
		return order{}, fmt.Errorf("wait for the order: %w", err)
	}
	return o, nil
}

// finalize requests the certificate for a new key, downloads and verifies it.
func (c *client) finalize(ctx context.Context, orderURL, finalizeURL string, domains []string) (issued, error) {
	// A new key for every certificate limits the damage of a stolen one.
	key, keyPEM, err := generateKey()
	if err != nil {
		return issued{}, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: domains}, key)
	if err != nil {
		return issued{}, err
	}
	if _, err := c.post(ctx, finalizeURL, map[string]string{"csr": base64URL(csr)}); err != nil {
		return issued{}, fmt.Errorf("finalize the order: %w", err)
	}
	o, err := c.waitOrder(ctx, orderURL, "valid")
	if err != nil {
		return issued{}, err
	}
	r, err := c.post(ctx, o.Certificate, nil)
	if err != nil {
		return issued{}, fmt.Errorf("download the certificate: %w", err)
	}
	chain, leaf, err := verifyChain(r.body, &key.PublicKey, domains)
	if err != nil {
		return issued{}, fmt.Errorf("the downloaded certificate %w", err)
	}
	return issued{chainPEM: chain, keyPEM: keyPEM, leaf: leaf}, nil
}

// verifyChain checks that the leaf is usable with the key for all domains, because it is about
// to replace a working certificate. It returns only the certificates found in data.
func verifyChain(data []byte, key *ecdsa.PublicKey, domains []string) ([]byte, *x509.Certificate, error) {
	var chain []byte
	var leaf *x509.Certificate
	for {
		var block *pem.Block
		if block, data = pem.Decode(data); block == nil {
			break
		}
		if block.Type != pemCertificate {
			return nil, nil, errors.New("contains something else than certificates")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot be parsed: %w", err)
		}
		if leaf == nil {
			leaf = cert
		}
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: block.Bytes})...)
	}
	if leaf == nil {
		return nil, nil, errors.New("is empty")
	}
	if !key.Equal(leaf.PublicKey) {
		return nil, nil, errors.New("does not match the private key")
	}
	for _, domain := range domains {
		if !slices.ContainsFunc(leaf.DNSNames, func(name string) bool { return strings.EqualFold(name, domain) }) {
			return nil, nil, fmt.Errorf("does not cover %s", domain)
		}
	}
	return chain, leaf, nil
}

// reply is a successful response.
type reply struct {
	header http.Header
	body   []byte
}

// post sends a signed request. A nil payload makes it a POST-as-GET request.
func (c *client) post(ctx context.Context, url string, payload any) (reply, error) {
	var body []byte
	if payload != nil {
		var err error
		if body, err = json.Marshal(payload); err != nil {
			return reply{}, err
		}
	}
	r, err := c.postOnce(ctx, url, body)
	var p *problem
	if errors.As(err, &p) && p.Type == badNonce {
		// Nonces expire on the server. The error response has brought a new one.
		r, err = c.postOnce(ctx, url, body)
	}
	return r, err
}

func (c *client) postOnce(ctx context.Context, url string, payload []byte) (reply, error) {
	if c.nonce == "" {
		if _, err := c.do(ctx, http.MethodHead, c.directory.NewNonce, nil); err != nil {
			return reply{}, err
		}
		if c.nonce == "" {
			return reply{}, errors.New("the authority sent no nonce")
		}
	}
	header := protectedHeader{Nonce: c.nonce, URL: url, Kid: c.kid}
	if c.kid == "" {
		header.JWK = publicJWK(c.key)
	}
	c.nonce = "" // used up, even if the request fails
	body, err := sign(c.key, header, payload)
	if err != nil {
		return reply{}, err
	}
	return c.do(ctx, http.MethodPost, url, body)
}

// do sends one request and remembers the nonce of the response, also that of an error.
func (c *client) do(ctx context.Context, method, url string, body []byte) (reply, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return reply{}, err
	}
	req.Header.Set("User-Agent", "orbita-acme") // mandatory, RFC 8555, section 6.1
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/jose+json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if nonce := resp.Header.Get("Replay-Nonce"); nonce != "" {
		c.nonce = nonce
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return reply{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		p := &problem{}
		if json.Unmarshal(data, p) != nil {
			p = &problem{} // for example an HTML page of a gateway
		}
		p.status = resp.StatusCode
		return reply{}, p
	}
	return reply{header: resp.Header, body: data}, nil
}

// poll reads a resource until done returns true or an error.
func poll[T any](ctx context.Context, c *client, url string, done func(T) (bool, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	for {
		r, err := c.post(ctx, url, nil)
		if err != nil {
			return zero, err
		}
		var value T // a new one each time, so that no field of an older response survives
		if err := json.Unmarshal(r.body, &value); err != nil {
			return zero, errors.New("unexpected response")
		}
		if ok, err := done(value); ok || err != nil {
			return value, err
		}
		delay := c.pollInterval
		if seconds, err := strconv.Atoi(r.header.Get("Retry-After")); err == nil && seconds > 0 {
			delay = max(delay, min(time.Duration(seconds)*time.Second, maxPollDelay))
		}
		if err := sleep(ctx, delay); err != nil {
			return zero, err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
