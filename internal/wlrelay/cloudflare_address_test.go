package wlrelay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/dns"
)

const nodeName = "de-node-1.example.net"

// addressAPI is a Cloudflare API with the given records, which checks the query of searches.
type addressAPI struct {
	t        *testing.T
	records  []cloudflareRecord
	override func(*cloudflareRecord)
	wantType string
	method   string // of the write, empty if there was none
	path     string
	written  cloudflareRecord
}

func (a *addressAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var result any = a.records
	if r.Method == http.MethodGet {
		if q := r.URL.Query(); q.Get("type") != a.wantType || q.Get("name") != nodeName {
			a.t.Errorf("unexpected query %v", q)
		}
	} else {
		a.method, a.path = r.Method, r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&a.written); err != nil {
			a.t.Error(err)
		}
		saved := a.written
		if a.override != nil {
			a.override(&saved)
		}
		result = saved
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
}

func TestUpsertAddress(t *testing.T) {
	const collection = "/zones/" + testZone + "/dns_records"
	existing := func(recordType string) []cloudflareRecord {
		return []cloudflareRecord{{ID: testRecord, Type: recordType, Name: strings.ToUpper(nodeName), Content: "x", Proxied: true}}
	}
	tests := []struct {
		name, ip, wantType string
		proxied            bool
		records            []cloudflareRecord
		method, path       string
		ttl                int
	}{
		{"create A", "8.8.8.8", "A", false, nil, http.MethodPost, collection, 60},
		{"create AAAA", "2606:4700:4700::1111", "AAAA", false, nil, http.MethodPost, collection, 60},
		{"update AAAA", "2606:4700:4700::1111", "AAAA", false, existing("AAAA"), http.MethodPatch, collection + "/" + testRecord, 60},
		{"proxied", "8.8.8.8", "A", true, existing("A"), http.MethodPatch, collection + "/" + testRecord, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Cloudflare may write IPv6 differently, which is still the same address.
			api := &addressAPI{t: t, records: tt.records, wantType: tt.wantType, override: func(r *cloudflareRecord) { r.Content = strings.ToUpper(r.Content) }}
			err := newCloudflareTest(t, api).UpsertAddress(context.Background(), dns.AddressRecord{
				ZoneID: testZone, Name: nodeName, IP: netip.MustParseAddr(tt.ip), Proxied: tt.proxied,
			})
			if err != nil {
				t.Fatal(err)
			}
			want := cloudflareRecord{Type: tt.wantType, Name: nodeName, Content: tt.ip, TTL: tt.ttl, Proxied: tt.proxied}
			if api.method != tt.method || api.path != tt.path || api.written != want {
				t.Errorf("got %s %s %+v, want %s %s %+v", api.method, api.path, api.written, tt.method, tt.path, want)
			}
		})
	}
}

func TestUpsertAddressRejects(t *testing.T) {
	valid := dns.AddressRecord{ZoneID: testZone, Name: nodeName, IP: netip.MustParseAddr("8.8.8.8")}
	record := cloudflareRecord{ID: testRecord, Type: "A", Name: nodeName}
	second := record
	second.ID = testZone
	with := func(change func(*dns.AddressRecord)) dns.AddressRecord {
		r := valid
		change(&r)
		return r
	}
	tests := map[string]struct {
		record dns.AddressRecord
		api    addressAPI
		writes bool
	}{
		"zone ID":          {record: with(func(r *dns.AddressRecord) { r.ZoneID = "../accounts" })},
		"name":             {record: with(func(r *dns.AddressRecord) { r.Name = "8.8.8.8" })},
		"no IP":            {record: with(func(r *dns.AddressRecord) { r.IP = netip.Addr{} })},
		"private IP":       {record: with(func(r *dns.AddressRecord) { r.IP = netip.MustParseAddr("fd00::1") })},
		"ambiguous name":   {record: valid, api: addressAPI{records: []cloudflareRecord{record, second}}},
		"strange ID":       {record: valid, api: addressAPI{records: []cloudflareRecord{{ID: "../x", Type: "A", Name: nodeName}}}},
		"saved as proxied": {record: valid, writes: true, api: addressAPI{override: func(r *cloudflareRecord) { r.Proxied = true }}},
		"saved other IP":   {record: valid, writes: true, api: addressAPI{override: func(r *cloudflareRecord) { r.Content = "1.1.1.1" }}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			api := &tt.api
			api.t, api.wantType = t, "A"
			if err := newCloudflareTest(t, api).UpsertAddress(context.Background(), tt.record); err == nil || strings.Contains(err.Error(), testToken) {
				t.Errorf("unexpected error: %v", err)
			}
			if (api.method != "") != tt.writes {
				t.Errorf("unexpected write: %q", api.method)
			}
		})
	}
}

func TestCheckPublicIP(t *testing.T) {
	for text, ok := range map[string]bool{
		"8.8.8.8": true, "2606:4700:4700::1111": true, "2a01:4f8::1": true,
		"10.0.0.1": false, "192.0.2.1": false, "::1": false, "::": false, "fe80::1": false, "fd00::1": false, "ff02::1": false,
		"2001:db8::1": false, "2002:808:808::1": false, "3fff::1": false, "::ffff:8.8.8.8": false, "64:ff9b::808:808": false,
	} {
		if err := CheckPublicIP(netip.MustParseAddr(text)); (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
	}
}
