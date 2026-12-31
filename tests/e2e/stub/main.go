// Command stub replaces the external services of the E2E testbed, so that it runs
// without internet access and always gives the same answers.
//
// It serves three host names on one listener:
//   - api.cloudflare.com: the few DNS API calls the panel makes for a relay swap. Changes
//     are written to the zone file of CoreDNS. The panel under test thus runs its
//     production code and needs no test hook.
//   - www.gstatic.com: the probe URL in the client's balancer config.
//   - whoami.example.test: returns the address of the caller, which is that of the exit
//     node. This shows the test which path the traffic took.
//
// Boundaries: test use only. The program is a single file of standard library code,
// because the container runs it with "go run" and cannot download modules.
package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// relayTTL is the only TTL accepted from the panel. The zone file keeps its own TTL of 2
// seconds, so that the test does not have to wait a minute for each swap.
const relayTTL = 60

func main() {
	api := &dnsAPI{
		zoneFile: os.Getenv("STUB_ZONE_FILE"), origin: "example.test",
		zoneID: os.Getenv("STUB_ZONE_ID"), token: os.Getenv("STUB_API_TOKEN"),
	}
	if api.zoneFile == "" || api.zoneID == "" || api.token == "" {
		log.Fatal("STUB_ZONE_FILE, STUB_ZONE_ID and STUB_API_TOKEN are required")
	}
	serve := func(addr string) *http.Server {
		return &http.Server{Addr: addr, Handler: newHandler(api), ReadHeaderTimeout: 5 * time.Second}
	}
	failed := make(chan error, 2)
	go func() { failed <- serve(":80").ListenAndServe() }()
	go func() { failed <- serve(":443").ListenAndServeTLS(os.Getenv("STUB_CERT"), os.Getenv("STUB_KEY")) }()
	log.Fatal(<-failed)
}

// newHandler routes by host name, like the separate servers it stands for.
func newHandler(api *dnsAPI) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("GET www.gstatic.com/generate_204", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET whoami.example.test/whoami", func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "unknown address", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, host)
	})
	const records = "api.cloudflare.com/client/v4/zones/{zone}/dns_records"
	mux.HandleFunc("GET "+records, api.list)
	mux.HandleFunc("PATCH "+records+"/{id}", api.update)
	return mux
}

// record is a DNS record in the wire format of the Cloudflare API v4.
type record struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

// recordID derives a stable ID from the name, so that the API needs no state besides the
// zone file.
func recordID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:16])
}

// dnsAPI emulates the DNS record API on top of a zone file.
type dnsAPI struct {
	zoneFile string
	origin   string // zone name without a trailing dot
	zoneID   string
	token    string

	mu sync.Mutex // serializes reading and rewriting the zone file
}

// authorize checks the token and the zone, or writes an error and returns false.
func (d *dnsAPI) authorize(w http.ResponseWriter, r *http.Request) bool {
	want := "Bearer " + d.token
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
		reply(w, http.StatusForbidden, nil, errors.New("invalid token"))
		return false
	}
	if r.PathValue("zone") != d.zoneID {
		reply(w, http.StatusNotFound, nil, errors.New("unknown zone"))
		return false
	}
	return true
}

func (d *dnsAPI) list(w http.ResponseWriter, r *http.Request) {
	if !d.authorize(w, r) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	zone, err := os.ReadFile(d.zoneFile)
	if err != nil {
		reply(w, http.StatusInternalServerError, nil, err)
		return
	}
	found := []record{} // never null in JSON
	name := strings.ToLower(r.URL.Query().Get("name"))
	if ip, ok := lookupA(string(zone), d.label(name)); ok {
		found = append(found, record{ID: recordID(name), Type: "A", Name: name, Content: ip, TTL: relayTTL})
	}
	reply(w, http.StatusOK, found, nil)
}

func (d *dnsAPI) update(w http.ResponseWriter, r *http.Request) {
	if !d.authorize(w, r) {
		return
	}
	var req record
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		reply(w, http.StatusBadRequest, nil, err)
		return
	}
	req.Name = strings.ToLower(req.Name)
	ip, err := netip.ParseAddr(req.Content)
	// Strict on purpose: a panel that forgot the short TTL or enabled the CDN proxy would
	// strand all clients after a real swap, so the test must fail here.
	if err != nil || !ip.Is4() || req.Type != "A" || req.TTL != relayTTL || req.Proxied ||
		r.PathValue("id") != recordID(req.Name) {
		reply(w, http.StatusBadRequest, nil, errors.New("not a valid relay record"))
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	zone, err := os.ReadFile(d.zoneFile)
	if err != nil {
		reply(w, http.StatusInternalServerError, nil, err)
		return
	}
	updated, err := replaceA(string(zone), d.label(req.Name), ip.String())
	if err != nil {
		reply(w, http.StatusNotFound, nil, err)
		return
	}
	if err := writeAtomic(d.zoneFile, updated); err != nil {
		reply(w, http.StatusInternalServerError, nil, err)
		return
	}
	log.Printf("%s now points to %s", req.Name, ip)
	req.ID = recordID(req.Name)
	reply(w, http.StatusOK, req, nil)
}

// label returns the name relative to the zone, or "" for a name outside of it.
func (d *dnsAPI) label(name string) string {
	label, ok := strings.CutSuffix(name, "."+d.origin)
	if !ok {
		return ""
	}
	return label
}

// reply writes the response envelope of the Cloudflare API.
func reply(w http.ResponseWriter, status int, result any, err error) {
	problems := []map[string]any{}
	if err != nil {
		problems = append(problems, map[string]any{"code": status, "message": err.Error()})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"success": err == nil, "errors": problems, "messages": []string{}, "result": result,
	}); err != nil {
		log.Printf("write response: %v", err)
	}
}

// serialPattern finds the SOA serial by its comment, see zone.example.test.
var serialPattern = regexp.MustCompile(`(?m)^(\s*)(\d+)(\s*;\s*serial\b)`)

// aPattern matches the A record of a label in the simple one-line form of the zone file.
func aPattern(label string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^(` + regexp.QuoteMeta(label) + `[ \t]+(?:\d+[ \t]+)?IN[ \t]+A[ \t]+)([0-9.]+)`)
}

// lookupA returns the address of a label.
func lookupA(zone, label string) (string, bool) {
	if label == "" {
		return "", false
	}
	match := aPattern(label).FindStringSubmatch(zone)
	if match == nil {
		return "", false
	}
	return match[2], true
}

// replaceA changes the address of a label and raises the SOA serial. CoreDNS compares
// serials and would ignore a new address under the old one.
func replaceA(zone, label, ip string) (string, error) {
	if _, ok := lookupA(zone, label); !ok {
		return "", fmt.Errorf("the zone has no A record for %q", label)
	}
	match := serialPattern.FindStringSubmatch(zone)
	if match == nil {
		return "", errors.New("the zone has no line marked as serial")
	}
	serial, err := strconv.ParseUint(match[2], 10, 32)
	if err != nil {
		return "", fmt.Errorf("SOA serial: %w", err)
	}
	zone = aPattern(label).ReplaceAllString(zone, "${1}"+ip)
	return serialPattern.ReplaceAllString(zone, fmt.Sprintf("${1}%d${3}", serial+1)), nil
}

// writeAtomic replaces the file by renaming, so that CoreDNS never reads half a zone.
func writeAtomic(path, content string) error {
	temp := path + ".tmp"
	if err := os.WriteFile(temp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(temp, path)
}
