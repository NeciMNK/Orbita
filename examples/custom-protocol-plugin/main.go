// Command custom-protocol-plugin is a minimal external protocol plugin for Orbita.
//
// It implements the four routes of docs/plugin-sdk.md for an imaginary protocol that
// has one setting, a greeting. The panel finds it through plugin.json and calls it over
// loopback HTTP. The plugin imports nothing from Orbita: any language will do.
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

const (
	listenAddr = "127.0.0.1:9701" // must match the endpoint in plugin.json
	tokenEnv   = "ORBITA_PLUGIN_DEMO_TOKEN"
	maxRequest = 4 << 20
)

// schema describes the inbound, from which the admin UI builds its form. The fields
// besides "settings" are the common ones of every Orbita inbound.
const schema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "Demo protocol inbound",
  "type": "object",
  "required": ["tag", "listen_port", "settings"],
  "properties": {
    "tag": {"type": "string", "title": "Tag", "minLength": 1},
    "listen_port": {"type": "integer", "title": "Listen port", "minimum": 1, "maximum": 65535},
    "settings": {
      "type": "object",
      "title": "Protocol settings",
      "required": ["greeting"],
      "properties": {
        "greeting": {"type": "string", "title": "Greeting", "minLength": 1, "default": "hello"}
      }
    }
  }
}`

// inbound holds the fields of an Orbita inbound that this plugin uses.
type inbound struct {
	Tag        string `json:"tag"`
	ListenPort int    `json:"listen_port"`
	Settings   struct {
		Greeting string `json:"greeting"`
	} `json:"settings"`
}

func (in inbound) check() error {
	if in.Settings.Greeting == "" {
		return errors.New("settings.greeting: must not be empty")
	}
	return nil
}

// user is a VPN user. Email is empty in client requests.
type user struct {
	Email string `json:"email"`
	UUID  string `json:"uuid"`
}

func main() {
	token := os.Getenv(tokenEnv)
	if token == "" {
		log.Fatalf("set %s to the same random value as for the panel", tokenEnv)
	}
	server := &http.Server{
		Addr: listenAddr, Handler: newHandler(token),
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
	}
	log.Printf("listening on %s", listenAddr)
	log.Fatal(server.ListenAndServe())
}

// newHandler returns the plugin API. Every request must carry the token, because other
// local users can reach a loopback port as well.
func newHandler(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /schema", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, json.RawMessage(schema))
	})
	mux.HandleFunc("POST /validate", validate)
	mux.HandleFunc("POST /render-server", renderServer)
	mux.HandleFunc("POST /render-client", renderClient)

	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Constant time, so that response times do not reveal the token.
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			fail(w, http.StatusUnauthorized, "", "missing or wrong token")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func validate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Inbound inbound `json:"inbound"`
	}
	if !read(w, r, &req) {
		return
	}
	// An invalid inbound is a regular result and not an HTTP error.
	if err := req.Inbound.check(); err != nil {
		reply(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	reply(w, http.StatusOK, map[string]any{"valid": true})
}

func renderServer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Inbound inbound `json:"inbound"`
		Users   []user  `json:"users"`
	}
	if !read(w, r, &req) {
		return
	}
	accounts := make(map[string]string, len(req.Users))
	for _, u := range req.Users {
		accounts[u.Email] = u.UUID
	}
	reply(w, http.StatusOK, map[string]any{"config": map[string]any{
		"listen":   net.JoinHostPort("", strconv.Itoa(req.Inbound.ListenPort)),
		"greeting": req.Inbound.Settings.Greeting,
		"accounts": accounts,
	}})
}

func renderClient(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Host struct {
			Name    string  `json:"name"`
			Domain  string  `json:"domain"`
			Port    int     `json:"port"`
			Inbound inbound `json:"inbound"`
		} `json:"host"`
		User   user   `json:"user"`
		Format string `json:"format"`
	}
	if !read(w, r, &req) {
		return
	}
	if req.Format != "uri" {
		fail(w, http.StatusUnprocessableEntity, "unsupported_format", "only uri is supported")
		return
	}
	link := url.URL{
		Scheme:   "demo",
		User:     url.User(req.User.UUID),
		Host:     net.JoinHostPort(req.Host.Domain, strconv.Itoa(req.Host.Port)),
		RawQuery: url.Values{"greeting": {req.Host.Inbound.Settings.Greeting}}.Encode(),
		Fragment: req.Host.Name,
	}
	reply(w, http.StatusOK, map[string]string{"uri": link.String()})
}

// read decodes the request body and answers malformed ones itself.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest)).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "", "malformed request body")
		return false
	}
	return true
}

func fail(w http.ResponseWriter, status int, code, message string) {
	reply(w, status, map[string]string{"error": message, "code": code})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write response: %v", err)
	}
}
