package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/NeciMNK/orbita/internal/atomicfile"
)

const (
	// DefaultPropagationDelay is the time that new TXT records get to reach all name servers.
	DefaultPropagationDelay = 10 * time.Second

	renewBefore         = 30 * 24 * time.Hour
	renewInterval       = 12 * time.Hour
	defaultPollInterval = 2 * time.Second
	issueTimeout        = 10 * time.Minute // for a whole order

	maxCertificates = 100
	maxErrorLength  = 500

	recordFile = "certificate.json"
	chainFile  = "fullchain.pem"
	keyFile    = "privkey.pem"
)

// Status is the state of a certificate.
type Status string

// Certificate states. StatusError does not mean that there is no usable certificate: after a
// failed renewal the old one stays in place, see Certificate.NotAfter.
const (
	StatusPending  Status = "pending"  // first issuance is running
	StatusActive   Status = "active"   // issued
	StatusRenewing Status = "renewing" // replacement is running, the old files are in place
	StatusError    Status = "error"    // the latest attempt has failed
)

// Certificate is the Certificate schema of api/openapi.yaml. It contains no secrets.
type Certificate struct {
	ID        string     `json:"id"`
	Domains   []string   `json:"domains"` // never changed after creation, so copies may share it
	Provider  string     `json:"provider"`
	DNSZoneID string     `json:"dns_zone_id"`
	Email     string     `json:"email"`
	Staging   bool       `json:"staging"`
	AutoRenew bool       `json:"auto_renew"`
	Status    Status     `json:"status"`
	NotBefore *time.Time `json:"not_before"` // nil until the first success
	NotAfter  *time.Time `json:"not_after"`
	LastError string     `json:"last_error"`
	CertPath  string     `json:"cert_path"`
	KeyPath   string     `json:"key_path"`
	// ApplyToSub makes the subscription server use the certificate after every success. It is
	// stored, so that it also holds for automatic renewals.
	ApplyToSub bool      `json:"apply_to_sub"`
	CreatedAt  time.Time `json:"created_at"`
}

// busy reports whether an attempt is running or waiting for its turn.
func (c Certificate) busy() bool { return c.Status == StatusPending || c.Status == StatusRenewing }

// due reports whether the certificate must be renewed now. One that was never issued is left to
// the admin: repeating a wrong request would only use up the rate limits of the authority.
func (c Certificate) due(now time.Time) bool {
	return c.AutoRenew && !c.busy() && c.NotAfter != nil && c.NotAfter.Sub(now) < renewBefore
}

// entry is the content of certificate.json. The token is kept apart from Certificate, so that
// no API response can ever contain it.
type entry struct {
	Certificate
	// DNSAPIToken is set if the request brought its own token. Without it, the certificate
	// could not be renewed automatically.
	DNSAPIToken string `json:"dns_api_token,omitempty"`
}

// Options configures a Manager.
type Options struct {
	DataDir string // required; everything is stored in its subdirectory "certs"
	// Client supplies the transport for all requests, normally that of the outbound proxy. Nil
	// means the default transport.
	Client *http.Client
	// DNSAPIToken is the Cloudflare token for requests without one. It may be empty. It is a
	// credential, never log it.
	DNSAPIToken string
	// PropagationDelay is normally DefaultPropagationDelay. 0 means no delay.
	PropagationDelay time.Duration
	Logger           *slog.Logger // defaults to slog.Default()
	// OnSubCertificate is called after a certificate with ApplyToSub was issued or renewed. It
	// may call the manager. It is optional.
	OnSubCertificate func(Certificate)

	// DirectoryURL replaces the directory of Let's Encrypt, and CloudflareURL the base URL of
	// the Cloudflare API. Both are meant for tests.
	DirectoryURL  string
	CloudflareURL string
	// PollInterval is the time between two status requests; 0 means 2 seconds.
	PollInterval time.Duration
}

// Manager owns all certificates. It is safe for concurrent use.
type Manager struct {
	opts Options
	dir  string // absolute path of "certs"

	ctx    context.Context // ends all work in the background
	cancel context.CancelFunc
	wg     sync.WaitGroup // running attempts

	// turn admits one attempt at a time. Orders are rare, and this way two of them can neither
	// create the account key twice nor hit the rate limits together.
	turn chan struct{}

	mu      sync.Mutex // guards entries, including their files certificate.json
	entries []*entry   // in creation order
}

// New loads the stored certificates. Attempts end with ctx or Close; the caller must call Close.
// A damaged record is an error, because skipping it would silently end its renewal.
func New(ctx context.Context, opts Options) (*Manager, error) {
	if opts.DataDir == "" {
		return nil, errors.New("acme: a data directory is required")
	}
	if opts.DNSAPIToken != "" && !validToken(opts.DNSAPIToken) {
		return nil, errors.New("acme: the DNS API token must be printable ASCII without spaces")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
	}
	// Absolute, because admins copy the paths into the configuration of other programs.
	dir, err := filepath.Abs(filepath.Join(opts.DataDir, "certs"))
	if err != nil {
		return nil, fmt.Errorf("acme: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("acme: %w", err)
	}
	m := &Manager{opts: opts, dir: dir, turn: make(chan struct{}, 1)}
	if err := m.load(); err != nil {
		return nil, fmt.Errorf("acme: %w", err)
	}
	m.ctx, m.cancel = context.WithCancel(ctx)
	return m, nil
}

// Close cancels running attempts and waits until they have removed their DNS records.
func (m *Manager) Close() {
	m.cancel()
	// begin checks the context with mu held. After this point it cannot add to wg any more.
	m.mu.Lock()
	m.mu.Unlock() //nolint:staticcheck // an empty critical section is intended
	m.wg.Wait()
}

var idPattern = regexp.MustCompile(`^cert-[0-9a-f]{32}$`)

// load reads all records from disk.
func (m *Manager) load() error {
	dirs, err := os.ReadDir(m.dir)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if !dir.IsDir() || !idPattern.MatchString(dir.Name()) {
			continue // account keys and files of others
		}
		path := filepath.Join(m.dir, dir.Name(), recordFile)
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			// Left by a crash during creation or deletion.
			m.opts.Logger.Warn("ignoring a certificate directory without a record", "dir", dir.Name())
			continue
		}
		if err != nil {
			return err
		}
		e := &entry{}
		if json.Unmarshal(data, e) != nil || e.ID != dir.Name() || len(e.Domains) == 0 {
			return fmt.Errorf("%s is damaged", path) // without quoting the content
		}
		// Derived instead of read, because the data directory may have been moved.
		e.CertPath, e.KeyPath = m.path(e.ID, chainFile), m.path(e.ID, keyFile)
		m.checkFiles(e)
		m.entries = append(m.entries, e)
	}
	slices.SortStableFunc(m.entries, func(a, b *entry) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return nil
}

// checkFiles brings a loaded record in line with the files, which are what other programs use.
// Both can differ after a crash.
func (m *Manager) checkFiles(e *entry) {
	interrupted := e.busy()
	pair, err := tls.LoadX509KeyPair(e.CertPath, e.KeyPath) // also checks that they match
	switch {
	case err == nil:
		e.setValidity(pair.Leaf.NotBefore, pair.Leaf.NotAfter)
		if interrupted {
			e.Status = StatusActive
		}
	case interrupted:
		e.Status, e.LastError = StatusError, "interrupted by a restart of the panel"
	case e.NotAfter != nil:
		e.Status, e.LastError = StatusError, "the certificate files are missing or damaged, renew the certificate"
	}
}

func (e *entry) setValidity(notBefore, notAfter time.Time) {
	notBefore, notAfter = notBefore.UTC(), notAfter.UTC()
	e.NotBefore, e.NotAfter = &notBefore, &notAfter
}

func (m *Manager) path(id, name string) string { return filepath.Join(m.dir, id, name) }

// save writes the record of e with mode 0600, because it may contain a token. It requires mu.
func (m *Manager) save(e *entry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return atomicfile.Write(m.path(e.ID, recordFile), data, 0o600)
}

// find requires mu.
func (m *Manager) find(id string) (*entry, error) {
	i := slices.IndexFunc(m.entries, func(e *entry) bool { return e.ID == id })
	if i < 0 {
		return nil, ErrNotFound
	}
	return m.entries[i], nil
}

// List returns all certificates in creation order.
func (m *Manager) List() []Certificate {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Certificate, len(m.entries))
	for i, e := range m.entries {
		out[i] = e.Certificate
	}
	return out
}

// Create stores a new certificate and issues it in the background, because an order takes longer
// than an HTTP request may. The result shows up in List.
func (m *Manager) Create(req Request) (Certificate, error) {
	req, err := req.normalize()
	if err != nil {
		return Certificate{}, err
	}
	if req.DNSAPIToken == "" && m.opts.DNSAPIToken == "" {
		return Certificate{}, fmt.Errorf("%w: a Cloudflare API token is required, because the panel has no default one", ErrInvalid)
	}
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	id := "cert-" + hex.EncodeToString(b[:])
	e := &entry{
		Certificate: Certificate{
			ID: id, Domains: req.Domains, Provider: ProviderCloudflare, DNSZoneID: req.DNSZoneID,
			Email: req.Email, Staging: req.Staging, AutoRenew: req.AutoRenew, ApplyToSub: req.ApplyToSub,
			CertPath: m.path(id, chainFile), KeyPath: m.path(id, keyFile), CreatedAt: time.Now().UTC(),
		},
		DNSAPIToken: req.DNSAPIToken,
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) >= maxCertificates {
		return Certificate{}, ErrTooMany
	}
	if err := os.Mkdir(filepath.Join(m.dir, id), 0o700); err != nil {
		return Certificate{}, fmt.Errorf("acme: %w", err)
	}
	if err := m.begin(e); err != nil {
		_ = os.RemoveAll(filepath.Join(m.dir, id))
		return Certificate{}, err
	}
	m.entries = append(m.entries, e)
	go m.attempt(*e)
	return e.Certificate, nil
}

// Renew replaces a certificate in the background, no matter how long it is still valid. It also
// repeats a failed first issuance.
func (m *Manager) Renew(id string) (Certificate, error) { return m.RenewFor(id, nil) }

// RenewFor is like Renew and also changes ApplyToSub, unless applyToSub is nil.
func (m *Manager) RenewFor(id string, applyToSub *bool) (Certificate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, err := m.find(id)
	if err != nil {
		return Certificate{}, err
	}
	previous := e.ApplyToSub
	if applyToSub != nil {
		if err := checkApplyToSub(*applyToSub, e.Staging); err != nil {
			return Certificate{}, err
		}
		e.ApplyToSub = *applyToSub // saved by begin
	}
	if err := m.begin(e); err != nil {
		e.ApplyToSub = previous
		return Certificate{}, err
	}
	go m.attempt(*e)
	return e.Certificate, nil
}

// Delete removes a certificate and its files. It is not revoked.
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, err := m.find(id)
	if err != nil {
		return err
	}
	if e.busy() {
		return ErrBusy // the attempt would write into the deleted directory
	}
	// Files first: if this fails, the record remains and the admin can try again.
	if err := os.RemoveAll(filepath.Join(m.dir, id)); err != nil {
		return fmt.Errorf("acme: %w", err)
	}
	m.entries = slices.DeleteFunc(m.entries, func(other *entry) bool { return other == e })
	return nil
}

// Run renews certificates until ctx ends, first at once and then every 12 hours.
func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(renewInterval)
	defer ticker.Stop()
	for {
		m.renewDue()
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// renewDue renews all certificates that expire soon, one after the other. Failed ones are due
// again next time.
func (m *Manager) renewDue() {
	for _, c := range m.List() {
		if !c.due(time.Now()) {
			continue
		}
		m.mu.Lock()
		e, err := m.find(c.ID)
		if err == nil {
			err = m.begin(e)
		}
		if err != nil { // deleted or started by an admin in the meantime, or shutdown
			m.mu.Unlock()
			m.opts.Logger.Info("skipping a certificate renewal", "id", c.ID, "reason", err)
			continue
		}
		job := *e
		m.mu.Unlock()
		m.attempt(job)
	}
}

// begin marks a certificate as busy. After a success the caller must run attempt, which marks
// the end. It requires mu.
func (m *Manager) begin(e *entry) error {
	if e.busy() {
		return ErrBusy
	}
	if err := m.ctx.Err(); err != nil {
		return fmt.Errorf("acme: the panel is stopping: %w", err)
	}
	previous := e.Certificate
	e.Status, e.LastError = StatusRenewing, ""
	if e.NotAfter == nil {
		e.Status = StatusPending
	}
	if err := m.save(e); err != nil {
		e.Certificate = previous
		return fmt.Errorf("acme: %w", err)
	}
	m.wg.Add(1)
	return nil
}

// attempt issues the certificate described by job, a copy of the entry, and records the outcome.
func (m *Manager) attempt(job entry) {
	defer m.wg.Done()
	result, err := m.issue(job)
	// Called without the lock, because the receiver may list the certificates.
	if c := m.finish(job, result, err); err == nil && c.ApplyToSub && m.opts.OnSubCertificate != nil {
		m.opts.OnSubCertificate(c)
	}
}

// finish records the outcome of an attempt and returns the certificate.
func (m *Manager) finish(job entry, result issued, err error) Certificate {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, findErr := m.find(job.ID)
	if findErr != nil {
		return Certificate{} // cannot happen, because Delete refuses busy certificates
	}
	if err != nil {
		e.Status, e.LastError = StatusError, m.sanitize(err, job.DNSAPIToken)
		m.opts.Logger.Error("certificate was not issued", "id", e.ID, "domains", e.Domains, "error", e.LastError)
	} else {
		e.Status = StatusActive
		e.setValidity(result.leaf.NotBefore, result.leaf.NotAfter)
		m.opts.Logger.Info("certificate issued", "id", e.ID, "domains", e.Domains, "not_after", e.NotAfter)
		if e.ApplyToSub {
			m.releaseSub(e)
		}
	}
	m.saveOrLog(e)
	return e.Certificate
}

// releaseSub clears ApplyToSub of all certificates but the given one. Otherwise each renewal
// would switch the subscription server to another certificate. This waits for the success of
// the new one, so that a failed order leaves the old one in charge. It requires mu.
func (m *Manager) releaseSub(keep *entry) {
	for _, other := range m.entries {
		if other != keep && other.ApplyToSub {
			other.ApplyToSub = false
			m.saveOrLog(other)
		}
	}
}

// saveOrLog is save for callers that cannot fail any more. The state in memory is right, and
// load repairs the file from the certificate. It requires mu.
func (m *Manager) saveOrLog(e *entry) {
	if err := m.save(e); err != nil {
		m.opts.Logger.Error("could not save a certificate record", "id", e.ID, "error", err)
	}
}

// issue obtains a certificate and puts its files in place.
func (m *Manager) issue(job entry) (issued, error) {
	select {
	case m.turn <- struct{}{}:
		defer func() { <-m.turn }()
	case <-m.ctx.Done():
		return issued{}, m.ctx.Err()
	}
	ctx, cancel := context.WithTimeout(m.ctx, issueTimeout)
	defer cancel()

	token := job.DNSAPIToken
	if token == "" {
		token = m.opts.DNSAPIToken
	}
	provider, err := NewCloudflare(token, m.opts.Client)
	if err != nil {
		return issued{}, err // after a restart without the default token
	}
	if m.opts.CloudflareURL != "" {
		provider.baseURL = m.opts.CloudflareURL
	}
	key, err := m.accountKey(job.Staging)
	if err != nil {
		return issued{}, fmt.Errorf("ACME account key: %w", err)
	}
	directoryURL := productionDirectory
	if job.Staging {
		directoryURL = stagingDirectory
	}
	if m.opts.DirectoryURL != "" {
		directoryURL = m.opts.DirectoryURL
	}
	c := &client{
		http: withoutRedirects(m.opts.Client, acmeTimeout), directoryURL: directoryURL,
		key: key, pollInterval: m.opts.PollInterval, logger: m.opts.Logger,
	}
	result, err := c.obtain(ctx, job.Domains, job.Email,
		solver{provider: provider, zoneID: job.DNSZoneID, delay: m.opts.PropagationDelay})
	if err != nil {
		return issued{}, err
	}
	if err := install(job.CertPath, job.KeyPath, result); err != nil {
		return issued{}, fmt.Errorf("store the certificate: %w", err)
	}
	return result, nil
}

// install replaces key and chain. Two files cannot be replaced in one step, so a failure of the
// second one restores the first: the pair on disk must stay usable.
func install(certPath, keyPath string, result issued) error {
	oldKey, err := os.ReadFile(keyPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := atomicfile.Write(keyPath, result.keyPEM, 0o600); err != nil {
		return err
	}
	if err := atomicfile.Write(certPath, result.chainPEM, 0o644); err != nil {
		if oldKey != nil {
			return errors.Join(err, atomicfile.Write(keyPath, oldKey, 0o600))
		}
		return err
	}
	return nil
}

// accountKey loads the account key of an environment or creates it. A damaged file is an error:
// a new key would silently abandon the account.
func (m *Manager) accountKey(staging bool) (*ecdsa.PrivateKey, error) {
	name := "account-prod.key"
	if staging {
		name = "account-staging.key"
	}
	path := filepath.Join(m.dir, name)
	data, err := os.ReadFile(path)
	if err == nil {
		return parseKey(data)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	key, keyPEM, err := generateKey()
	if err != nil {
		return nil, err
	}
	return key, atomicfile.Write(path, keyPEM, 0o600)
}

// sanitize turns an error into text for admins. Large parts of it come from other servers, so
// tokens are masked in case one repeats them, and control characters and excess length removed.
func (m *Manager) sanitize(err error, tokens ...string) string {
	if m.ctx.Err() != nil {
		return "interrupted by a shutdown of the panel"
	}
	text := err.Error()
	for _, token := range append(tokens, m.opts.DNSAPIToken) {
		if token != "" {
			text = strings.ReplaceAll(text, token, "***")
		}
	}
	runes := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, text))
	if len(runes) > maxErrorLength {
		runes = append(runes[:maxErrorLength], '…')
	}
	return string(runes)
}
