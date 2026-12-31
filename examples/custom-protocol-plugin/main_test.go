package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// TestExampleWithLoader keeps the published example and the loader compatible. It uses
// the real plugin.json, with only the endpoint replaced by a free port.
func TestExampleWithLoader(t *testing.T) {
	server := httptest.NewServer(newHandler("secret"))
	defer server.Close()

	data, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest protocol.PluginManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Endpoint != "http://"+listenAddr || manifest.AuthTokenEnv != tokenEnv {
		t.Errorf("plugin.json does not match the plugin: %+v", manifest)
	}
	manifest.Endpoint = server.URL
	if data, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "demo.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	registry := protocol.NewRegistry()
	token := "secret"
	loader := protocol.ExternalPluginLoader{Dir: dir, Getenv: func(string) string { return token }}
	if ids, err := loader.Load(context.Background(), registry); err != nil || len(ids) != 1 {
		t.Fatalf("Load: %v, %v", ids, err)
	}
	driver, _ := registry.Get(manifest.ID)

	if err := driver.ValidateInbound([]byte(`{"tag":"d","listen_port":9000,"settings":{}}`)); err == nil {
		t.Error("an empty greeting was accepted")
	}
	in := protocol.Inbound{Tag: "d", ListenPort: 9000, Settings: []byte(`{"greeting":"hi"}`)}
	config, err := driver.RenderServerConfig(in, []protocol.UserCredential{{Email: "a", UUID: "u-1"}})
	if want := `{"accounts":{"a":"u-1"},"greeting":"hi","listen":":9000"}`; err != nil || string(config) != want {
		t.Errorf("RenderServerConfig: got %s, %v, want %s", config, err, want)
	}
	host := protocol.Host{Name: "NL 1", Domain: "nl.example.net", Port: 443, Inbound: in}
	out, err := driver.RenderClient(host, protocol.UserCredential{UUID: "u-1"}, protocol.SubFormatURI)
	if err != nil || out.URI != "demo://u-1@nl.example.net:443?greeting=hi#NL%201" {
		t.Errorf("RenderClient: got %+v, %v", out, err)
	}
	if _, err := driver.RenderClient(host, protocol.UserCredential{UUID: "u-1"}, protocol.SubFormatXray); !errors.Is(err, protocol.ErrUnsupportedFormat) {
		t.Errorf("RenderClient for xray: got %v, want ErrUnsupportedFormat", err)
	}

	token = "wrong"
	if _, err := loader.Load(context.Background(), protocol.NewRegistry()); err == nil {
		t.Error("a wrong token was accepted")
	}
}
