package dns

import (
	"errors"
	"strings"
	"testing"
)

const testZone = "0123456789abcdef0123456789abcdef"

func TestNormalize(t *testing.T) {
	got, err := Settings{
		Enabled: true, Provider: ProviderCloudflare, BaseDomain: " Example.COM ", ZoneID: testZone, APIToken: "secret",
	}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseDomain != "example.com" || got.SubdomainTemplate != DefaultTemplate || got.APIToken != "secret" || !got.CanPublish() {
		t.Errorf("unexpected settings: %+v", got)
	}
	if got, err := DefaultSettings().Normalize(); err != nil || got != DefaultSettings() || got.Enabled || got.CanPublish() {
		t.Errorf("the defaults are not normalized: %+v, %v", got, err)
	}
}

func TestNormalizeRejects(t *testing.T) {
	const secret = "se cret"
	tests := map[string]func(*Settings){
		"provider":            func(s *Settings) { s.Provider = "other" },
		"base domain":         func(s *Settings) { s.BaseDomain = "https://example.com" },
		"IP as base domain":   func(s *Settings) { s.BaseDomain = "192.0.2.1" },
		"missing base domain": func(s *Settings) { s.Enabled, s.BaseDomain = true, "" },
		"zone":                func(s *Settings) { s.ZoneID = "../accounts" },
		"token with space":    func(s *Settings) { s.APIToken = secret },
		"token with newline":  func(s *Settings) { s.APIToken = "a\nb" },
		"token length":        func(s *Settings) { s.APIToken = strings.Repeat("a", maxTokenLength+1) },
		"no number":           func(s *Settings) { s.SubdomainTemplate = "{cc}-node" },
		"two numbers":         func(s *Settings) { s.SubdomainTemplate = "{n}-{n}" },
		"unknown placeholder": func(s *Settings) { s.SubdomainTemplate = "{city}-{n}" },
		"leading hyphen":      func(s *Settings) { s.SubdomainTemplate = "-{n}" },
		"wildcard":            func(s *Settings) { s.SubdomainTemplate = "*.{n}" },
		"empty label":         func(s *Settings) { s.SubdomainTemplate = "a..{n}" },
		"label too long":      func(s *Settings) { s.SubdomainTemplate = strings.Repeat("a", 60) + "{n}" },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			s := DefaultSettings()
			s.BaseDomain = "example.com"
			change(&s)
			_, err := s.Normalize()
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error contains the token: %v", err)
			}
		})
	}
}

func TestNextName(t *testing.T) {
	tests := []struct {
		name, template, country string
		used                    []string
		want                    string
		number                  int
	}{
		{"first", "", "DE", nil, "de-node-1.example.com", 1},
		{"second", "", "de", []string{"de-node-1.example.com"}, "de-node-2.example.com", 2},
		{"gap", "", "DE", []string{"de-node-1.example.com", "de-node-3.example.com"}, "de-node-2.example.com", 2},
		{"case", "", "DE", []string{"DE-Node-1.Example.com"}, "de-node-2.example.com", 2},
		{"other country", "", "NL", []string{"de-node-1.example.com"}, "nl-node-1.example.com", 1},
		{"other domain", "", "DE", []string{"de-node-1.example.net", "192.0.2.1", ""}, "de-node-1.example.com", 1},
		{"not a prefix match", "", "DE", []string{"de-node-10.example.com"}, "de-node-1.example.com", 1},
		{"duplicates", "", "DE", []string{"de-node-1.example.com", "de-node-1.example.com"}, "de-node-2.example.com", 2},
		{"several labels", "vpn{n}.{cc}", "US", []string{"vpn1.us.example.com"}, "vpn2.us.example.com", 2},
		{"without country", "node{n}", "US", []string{"node1.example.com"}, "node2.example.com", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Settings{BaseDomain: "example.com", SubdomainTemplate: tt.template}.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.NextName(tt.country, tt.used)
			if err != nil || got.FQDN != tt.want || got.Number != tt.number || got.Label+".example.com" != tt.want {
				t.Errorf("got %+v, %v; want %s", got, err, tt.want)
			}
		})
	}
}

func TestNextNameErrors(t *testing.T) {
	if _, err := DefaultSettings().NextName("DE", nil); !errors.Is(err, ErrNoBaseDomain) {
		t.Errorf("without a base domain: %v", err)
	}
	s := DefaultSettings()
	s.BaseDomain = "example.com"
	for _, country := range []string{"", "D", "DEU", "d1", "../"} {
		if _, err := s.NextName(country, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("country %q: %v", country, err)
		}
	}
}
