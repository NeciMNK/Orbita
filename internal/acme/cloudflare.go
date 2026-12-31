package acme

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// ProviderCloudflare is the Certificate.Provider value served by Cloudflare.
	ProviderCloudflare = "cloudflare"

	cloudflareAPI     = "https://api.cloudflare.com/client/v4"
	cloudflareTimeout = 10 * time.Second
	challengeTTL      = 60 // the lowest TTL that Cloudflare accepts on every plan
	maxResponse       = 1 << 20
)

// DNSChallengeProvider publishes the TXT records of DNS-01 challenges.
type DNSChallengeProvider interface {
	// PresentTXT creates a TXT record and returns its ID. It must not replace other records
	// of that name: example.com and *.example.com need two at the same time. The context is
	// never canceled, so implementations need a timeout of their own.
	PresentTXT(ctx context.Context, zoneID, fqdn, value string) (recordID string, err error)
	// CleanupTXT deletes a record created by PresentTXT. A missing record is not an error.
	CleanupTXT(ctx context.Context, zoneID, recordID string) error
}

// Cloudflare implements DNSChallengeProvider with the Cloudflare API v4. It is safe for
// concurrent use.
type Cloudflare struct {
	token   string // credential, must not appear in errors
	baseURL string
	client  *http.Client
}

var _ DNSChallengeProvider = (*Cloudflare)(nil)

// NewCloudflare returns a provider for an API token, which should be limited to editing the
// DNS records of the zones in question. The base client supplies the transport; it is copied.
func NewCloudflare(apiToken string, base *http.Client) (*Cloudflare, error) {
	if !validToken(apiToken) {
		return nil, errors.New("cloudflare: the API token must be non-empty printable ASCII without spaces")
	}
	return &Cloudflare{token: apiToken, baseURL: cloudflareAPI, client: withoutRedirects(base, cloudflareTimeout)}, nil
}

// withoutRedirects copies a client. Neither API redirects, and following a redirect could carry
// a token or a signed request elsewhere.
func withoutRedirects(base *http.Client, timeout time.Duration) *http.Client {
	var client http.Client
	if base != nil {
		client = *base
	}
	client.Timeout = timeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

// PresentTXT implements DNSChallengeProvider.
func (c *Cloudflare) PresentTXT(ctx context.Context, zoneID, fqdn, value string) (string, error) {
	// The ID becomes part of the URL path, so a crafted one could reach another endpoint.
	if !zoneIDPattern.MatchString(zoneID) {
		return "", errors.New("cloudflare: invalid zone ID")
	}
	var created struct {
		ID string `json:"id"`
	}
	_, err := c.call(ctx, http.MethodPost, "/zones/"+zoneID+"/dns_records", map[string]any{
		"type": "TXT", "name": fqdn, "content": value, "ttl": challengeTTL,
	}, &created)
	if err != nil {
		return "", err
	}
	if !zoneIDPattern.MatchString(created.ID) { // record IDs have the same form
		return "", errors.New("cloudflare: unexpected record ID in the response")
	}
	return created.ID, nil
}

// CleanupTXT implements DNSChallengeProvider.
func (c *Cloudflare) CleanupTXT(ctx context.Context, zoneID, recordID string) error {
	if !zoneIDPattern.MatchString(zoneID) || !zoneIDPattern.MatchString(recordID) {
		return errors.New("cloudflare: invalid zone or record ID")
	}
	status, err := c.call(ctx, http.MethodDelete, "/zones/"+zoneID+"/dns_records/"+recordID, nil, nil)
	if status == http.StatusNotFound {
		return nil // somebody else has removed it, which is what we want
	}
	return err
}

// call sends one API request and decodes the result field of the response into result, unless
// that is nil. The status is 0 if there was no response.
func (c *Cloudflare) call(ctx context.Context, method, path string, body, result any) (int, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("cloudflare: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return 0, fmt.Errorf("cloudflare: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("cloudflare: %w", err) // contains the URL, but no header
	}
	defer func() { _ = resp.Body.Close() }()

	var envelope struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&envelope)
	// Check all three signs of failure: gateways in between answer with HTML, and the API
	// itself reports errors in the envelope.
	if resp.StatusCode != http.StatusOK || decodeErr != nil || !envelope.Success {
		detail := "no details"
		if len(envelope.Errors) > 0 {
			detail = fmt.Sprintf("code %d: %s", envelope.Errors[0].Code, envelope.Errors[0].Message)
		}
		return resp.StatusCode, fmt.Errorf("cloudflare: %s failed with HTTP status %d (%s)", method, resp.StatusCode, detail)
	}
	if result != nil {
		if err := json.Unmarshal(envelope.Result, result); err != nil {
			return resp.StatusCode, fmt.Errorf("cloudflare: unexpected result: %w", err)
		}
	}
	return resp.StatusCode, nil
}
