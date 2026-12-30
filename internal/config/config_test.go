package config

import (
	"reflect"
	"strings"
	"testing"
)

func loadFrom(env map[string]string) (Config, error) {
	return load(
		func(key string) string { return env[key] },
		func() (string, error) { return "os-host", nil },
	)
}

func TestLoadDefaults(t *testing.T) {
	got, err := loadFrom(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{PanelListenAddr: "127.0.0.1:8080", SubListenAddr: "127.0.0.1:8081", NodeName: "os-host"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLoadValues(t *testing.T) {
	got, err := loadFrom(map[string]string{
		"PANEL_LISTEN_ADDR": ":9000",
		"SUB_LISTEN_ADDR":   "[::1]:9001",
		"DATABASE_URL":      "postgres://u:p@db/stratum",
		"MASTER_ENDPOINTS":  "m1.example.com:8443, m2.example.com:8443,",
		"NODE_NAME":         "nl-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		PanelListenAddr: ":9000",
		SubListenAddr:   "[::1]:9001",
		DatabaseURL:     "postgres://u:p@db/stratum",
		MasterEndpoints: []string{"m1.example.com:8443", "m2.example.com:8443"},
		NodeName:        "nl-1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLoadRejects(t *testing.T) {
	tests := []struct{ key, value string }{
		{"PANEL_LISTEN_ADDR", "8080"},
		{"PANEL_LISTEN_ADDR", "127.0.0.1:99999"},
		{"PANEL_LISTEN_ADDR", "127.0.0.1:8081"}, // same as the subscription default
		{"SUB_LISTEN_ADDR", "nope"},
		{"DATABASE_URL", "mysql://u:hunter2@db/x"},
		{"DATABASE_URL", "postgres://u:hunter2@db:bad port/x"},
		{"MASTER_ENDPOINTS", "m1.example.com"},
		{"MASTER_ENDPOINTS", ":8443"},
	}
	for _, tt := range tests {
		_, err := loadFrom(map[string]string{tt.key: tt.value})
		if err == nil {
			t.Errorf("%s=%q was accepted", tt.key, tt.value)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s error leaks the password: %v", tt.key, err)
		}
	}
}
