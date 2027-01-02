package api

// This file keeps the two secret base paths: the one of the panel (web UI and API) and the one of
// the subscription links.
//
// Data flow: main seeds the defaults from the environment before OpenState, and the state file wins
// from then on. An owner changes them with PUT /settings/paths. Handlers ask the store with every
// request, so a change needs no restart: BasePathHandler does it for the panel, subserver.Options.BasePath
// for subscriptions.
//
// Boundaries: a secret path only hides the panel from scanners. It replaces neither the login nor
// the rate limits, and everybody who sees a link knows it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/subserver"
)

const healthPath = "/api/v1/health"

// PathSettings are the base paths, and the PathSettings schema of api/openapi.yaml. Both are
// normalized: a leading slash, one segment, no trailing slash.
type PathSettings struct {
	// Panel is the prefix of the web UI and the API. It is empty if they are served from the root.
	Panel string `json:"panel_base_path"`
	// Sub is the prefix of subscription links. It is never empty.
	Sub string `json:"sub_base_path"`
}

// defaultPaths are those of all versions before the paths could be changed.
func defaultPaths() PathSettings { return PathSettings{Sub: subserver.DefaultBasePath} }

var (
	errInvalidPath = errors.New("invalid path")

	// pathSegment allows only characters that need no escaping in URLs, HTML, Nginx and shells,
	// because the paths become part of all of them.
	pathSegment = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// reservedSegments have a meaning of their own at the root of the panel or behind Nginx.
	reservedSegments = []string{"api", "assets", "health"}
)

// normalizePath returns "/segment" for a segment with or without surrounding slashes.
func normalizePath(name, text string) (string, error) {
	segment := strings.TrimSuffix(strings.TrimPrefix(text, "/"), "/")
	switch {
	case !pathSegment.MatchString(segment):
		return "", fmt.Errorf("%w: %s must be a single segment of 1-64 letters, digits, dashes or underscores", errInvalidPath, name)
	case slices.Contains(reservedSegments, strings.ToLower(segment)):
		return "", fmt.Errorf("%w: %s must not be /%s, which is reserved", errInvalidPath, name, strings.ToLower(segment))
	}
	return "/" + segment, nil
}

// normalize checks both paths and returns them in the stored form. An empty panel path or "/" means
// the root, and an empty subscription path the default.
func (p PathSettings) normalize() (PathSettings, error) {
	out := defaultPaths()
	var err error
	if p.Panel != "" && p.Panel != "/" {
		if out.Panel, err = normalizePath("panel_base_path", p.Panel); err != nil {
			return PathSettings{}, err
		}
	}
	if p.Sub != "" {
		if out.Sub, err = normalizePath("sub_base_path", p.Sub); err != nil {
			return PathSettings{}, err
		}
	}
	if out.Panel == out.Sub {
		// Every user knows the path of the subscriptions, so it would give the panel away.
		return PathSettings{}, fmt.Errorf("%w: panel_base_path and sub_base_path must differ", errInvalidPath)
	}
	return out, nil
}

// Paths returns the current base paths.
func (s *MemoryStore) Paths() PathSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.paths
}

// SeedPaths sets the paths that apply as long as the state file has none. Empty values select the
// defaults. It must be called before OpenState.
func (s *MemoryStore) SeedPaths(panel, sub string) error {
	paths, err := PathSettings{Panel: panel, Sub: sub}.normalize()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = paths
	return nil
}

// UpdatePaths replaces the paths by normalized ones.
func (s *MemoryStore) UpdatePaths(paths PathSettings, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	previous := s.paths
	s.paths = paths
	// The paths are secrets, and more admins can read the audit log than this setting.
	s.record("settings.paths.update", "settings", "paths", actor, map[string]any{
		"panel_changed": previous.Panel != paths.Panel, "sub_changed": previous.Sub != paths.Sub,
	})
}

// StoredPanelPath reads the base path of the panel from the state file, or returns an empty string.
// Like StoredTOTPSecret, it is meant for commands on the server that call the running panel.
func StoredPanelPath(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		return ""
	}
	var doc struct {
		Paths PathSettings `json:"paths"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return ""
	}
	return doc.Paths.Panel
}

// ----- Panel handler -----

type basePathKey struct{}

// RequestBasePath returns the prefix that BasePathHandler has removed from a request, or an empty
// string. Pages must use it in their links.
func RequestBasePath(ctx context.Context) string {
	base, _ := ctx.Value(basePathKey{}).(string)
	return base
}

// BasePathHandler serves next below the current base path of the panel. Without one, requests pass
// unchanged. Otherwise the prefix is removed, and all other paths answer a plain 404, so that a
// scanner cannot tell that there is a panel.
func (s *MemoryStore) BasePathHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := s.Paths().Panel
		switch {
		case base == "":
			next.ServeHTTP(w, r)
		case r.URL.Path == base:
			target := base + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			// Temporary, since browsers remember permanent ones and the path may change again.
			http.Redirect(w, r, target, http.StatusFound)
		case strings.HasPrefix(r.URL.Path, base+"/"):
			r = r.WithContext(context.WithValue(r.Context(), basePathKey{}, base))
			http.StripPrefix(base, next).ServeHTTP(w, r)
		case (r.URL.Path == "/health" || r.URL.Path == healthPath) && isLocalRequest(r):
			// The installer, the "orbita" menu and the container check do not know the path.
			r = r.Clone(r.Context())
			r.URL.Path, r.URL.RawPath = healthPath, ""
			next.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

// isLocalRequest reports whether a program on this machine has sent the request itself. Requests
// through a local reverse proxy come from loopback too, but carry a forwarding header or the public
// host name.
func isLocalRequest(r *http.Request) bool {
	for _, name := range []string{"X-Forwarded-For", "X-Real-Ip", "X-Forwarded-Proto", "X-Forwarded-Host", "Forwarded", "Via"} {
		if len(r.Header.Values(name)) > 0 {
			return false
		}
	}
	loopback := func(address string) bool {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			host = strings.Trim(address, "[]") // has no port
		}
		ip := net.ParseIP(host)
		return host == "localhost" || ip != nil && ip.IsLoopback()
	}
	return loopback(r.RemoteAddr) && loopback(r.Host)
}

// ----- Endpoints -----

// Both are reserved for owners by the route table in NewHandler, because the path of the panel is
// a secret.

func (s *server) getPaths(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.Paths())
}

func (s *server) updatePaths(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Pointers, because an empty panel path means the root: forgetting the field must not
		// publish a hidden panel. Missing ones stay unchanged.
		Panel *string `json:"panel_base_path"`
		Sub   *string `json:"sub_base_path"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	current := s.Store.Paths()
	paths, err := PathSettings{Panel: valueOr(req.Panel, current.Panel), Sub: valueOr(req.Sub, current.Sub)}.normalize()
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if paths != current {
		s.Store.UpdatePaths(paths, s.actor(r))
		if s.Routing != nil {
			s.Routing.Reconcile() // Nginx on a node may publish the subscriptions of this panel
		}
	}
	s.writeJSON(w, http.StatusOK, paths)
}
