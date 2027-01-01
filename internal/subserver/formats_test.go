package subserver

import (
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDisabledFormats(t *testing.T) {
	const browser = "Accept: text/html"
	for _, tt := range []struct {
		name            string
		disable         func(*Settings)
		query, header   string
		status          int
		wantContentType string
	}{
		{"explicit URI", func(s *Settings) { s.DisableURI = true }, "?format=uri", "", http.StatusNotFound, ""},
		{"explicit Xray", func(s *Settings) { s.DisableJSON = true }, "?format=xray", "", http.StatusNotFound, ""},
		{"explicit Sing-box", func(s *Settings) { s.DisableJSON = true }, "?format=singbox", "", http.StatusNotFound, ""},
		{"explicit Clash", func(s *Settings) { s.DisableClash = true }, "?format=clash", "", http.StatusNotFound, ""},
		{"explicit page", func(s *Settings) { s.DisableHTML = true }, "?format=html", "", http.StatusNotFound, ""},
		{"another format stays", func(s *Settings) { s.DisableURI = true }, "?format=clash", "", http.StatusOK, "text/yaml"},
		{"detected Clash", func(s *Settings) { s.DisableClash = true }, "", "User-Agent: mihomo/1", http.StatusOK, "text/plain"},
		{"detected JSON", func(s *Settings) { s.DisableJSON, s.DisableURI = true, true }, "", "User-Agent: Happ/1", http.StatusOK, "text/yaml"},
		{"browser without page", func(s *Settings) { s.DisableHTML = true }, "", browser, http.StatusOK, "text/plain"},
		{"browser without page and URI", func(s *Settings) { s.DisableHTML, s.DisableURI = true, true }, "", browser, http.StatusOK, "application/json"},
		{"detected by an edge node", func(s *Settings) { s.DisableClash = true }, "?format=clash&auto=1", "", http.StatusOK, "text/plain"},
		{"nothing left", func(s *Settings) { s.DisableURI, s.DisableJSON, s.DisableClash = true, true, true }, "", "", http.StatusNotFound, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			tt.disable(&s.source.settings)
			var headers []string
			if tt.header != "" {
				headers = append(headers, tt.header)
			}
			rec := s.get("/sub/"+testToken+tt.query, headers...)
			if rec.Code != tt.status || tt.status == http.StatusOK && !strings.HasPrefix(rec.Header().Get("Content-Type"), tt.wantContentType) {
				t.Errorf("got %d %s", rec.Code, rec.Header().Get("Content-Type"))
			}
		})
	}
}

func TestPageLinksOnlyEnabledFormats(t *testing.T) {
	s := newTestServer(t)
	s.source.settings.DisableJSON = true
	page := s.get("/sub/"+testToken, "Accept: text/html").Body.String()
	if !strings.Contains(page, "format=clash") || strings.Contains(page, "format=xray") || strings.Contains(page, "format=singbox") {
		t.Error("the page links the wrong formats")
	}
}

// TestEdgeNodeFollowsDisabledFormats checks that a format detected at the edge is no explicit one.
func TestEdgeNodeFollowsDisabledFormats(t *testing.T) {
	master := newTestServer(t)
	master.source.settings.DisableClash = true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "sub.example.com"
		master.http.ServeHTTP(w, r)
	}))
	defer server.Close()
	edge, err := NewEdgeHandler(EdgeOptions{Masters: []string{server.URL}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{"": http.StatusOK, "?format=clash": http.StatusNotFound} {
		req := httptest.NewRequest("GET", "/sub/"+testToken+query, nil)
		req.Header.Set("User-Agent", "mihomo/1")
		rec := httptest.NewRecorder()
		if edge.ServeHTTP(rec, req); rec.Code != want {
			t.Errorf("%q: got %d, want %d", query, rec.Code, want)
		}
	}
}

func TestHostsAreNotRepeated(t *testing.T) {
	s := newTestServer(t)
	s.source.catalog.Hosts = append(s.source.catalog.Hosts, testHosts(t)...)
	want := newTestServer(t)
	for _, format := range []string{"xray", "singbox", "clash", "uri"} {
		if got, once := len(s.fetch(format)), len(want.fetch(format)); got != once {
			t.Errorf("%s: %d bytes with repeated hosts, %d without", format, got, once)
		}
	}
}

func TestExternalLinks(t *testing.T) {
	const link = "ss://YWVzOnB3@other.example.net:8388#Other"
	s := newTestServer(t)
	s.source.catalog.ExternalLinks = []string{link, link}
	list, err := base64.StdEncoding.DecodeString(string(s.fetch("uri")))
	if err != nil || strings.Count(string(list), link) != 1 || !strings.HasSuffix(string(list), link) {
		t.Errorf("got %s (%v)", list, err)
	}
	if strings.Contains(string(s.fetch("clash")), "other.example.net") {
		t.Error("the link was translated")
	}
}
