// Package api implements the REST API defined in api/openapi.yaml.
//
// Data flow: NewHandler routes a request through the auth.Guard middleware
// (session, CSRF, role) to a handler, which validates the input and calls
// MemoryStore. The store applies the change and writes the audit log.
//
// Boundaries: only /health, /auth/login, /nodes/install.sh, /nodes/join, /masters/join and
// /masters/heartbeat are reachable without a session; the last three require a token instead.
// The API speaks plain HTTP and expects a reverse proxy to terminate TLS.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/backup"
	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/importer"
	"github.com/NeciMNK/orbita/internal/netproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
	"github.com/NeciMNK/orbita/internal/sniscan"
	"github.com/NeciMNK/orbita/internal/sysmetrics"
	"github.com/NeciMNK/orbita/internal/webhooks"
	"github.com/NeciMNK/orbita/internal/wlrelay"
)

const (
	maxBodyBytes      = 1 << 20
	maxDays           = 3650
	maxUsernameLength = 64
	dnsTimeout        = 15 * time.Second
)

// Options configures the API handler.
type Options struct {
	Registry *protocol.Registry
	Store    *MemoryStore
	// DNS may be nil; relay IP swaps then fail with 503.
	DNS ports.DNSProvider
	// NodeDNS creates the client that publishes the names of nodes, for the token in the settings. If
	// it is nil, publishing fails like with a provider that is down.
	NodeDNS dns.ProviderFactory
	// Health may be nil; the list of host health is then empty.
	Health HostHealthSource
	// Nodes may be nil; the node and topology routes then do not exist.
	Nodes *nodecontrol.Hub
	// Routing applies server-side routing to the nodes. The caller runs its loop. If it
	// is nil, one without a loop is created, which reacts to API changes but not to
	// changes of the node health.
	Routing *RoutingService
	// Cluster may be nil; the cluster routes then do not exist. The caller runs its loop.
	Cluster *cluster.Coordinator
	// JoinedTo is the URL of the panel that manages the cluster. It is empty on that panel
	// itself; on all others, changes of the masters are refused.
	JoinedTo string
	// CA and MasterEndpoints are handed to new masters. Without a CA, none can be added.
	CA              *pki.CA
	MasterEndpoints []string
	// Webhooks may be nil; the webhook routes then do not exist. The caller connects it
	// to the store with MemoryStore.OnEvent and closes it.
	Webhooks *webhooks.Dispatcher
	// Certificates may be nil; the certificate routes then do not exist. The caller runs its
	// renewal loop and closes it.
	Certificates *acme.Manager
	// Proxy may be nil; the routes for the outbound proxy then do not exist.
	Proxy *netproxy.Manager
	// Bridge may be nil; the status of the egress bridge is then always off. The caller runs it.
	Bridge *netproxy.Bridge
	// HosterClient reaches the APIs of hosting providers. If it is nil, one is used that refuses
	// internal addresses; only tests need another.
	HosterClient *http.Client
	// Backups may be nil; the backup routes then do not exist. The caller runs its schedule
	// and closes it.
	Backups *backup.Manager
	// Updates may be nil; the update routes then do not exist. The caller runs its checks.
	Updates SystemUpdater
	// Metrics observes the machine. The caller runs its loop from the start of the panel on. If
	// it is nil, one without a loop is created, whose values stay those of the start.
	Metrics *sysmetrics.Collector
	// Restart is called after an update was installed and shuts the panel down gracefully. It must
	// be nil unless something starts the panel again.
	Restart func()
	// Profiles are the regional domain lists that routing presets may refer to.
	Profiles routingpreset.Profiles
	Logger   *slog.Logger // defaults to slog.Default()
	Version  string
	// PublicURL is the panel URL for install commands. If empty, the Host header of
	// the admin's request is used. The base path of the panel is added to it.
	PublicURL string
	// SubPublicURL is the external base URL of the subscription server. It may be empty; see
	// subPublicURL.
	SubPublicURL string
	// Shutdown ends open event streams when closed. http.Server.Shutdown waits for
	// active requests and would otherwise hang on them. It may be nil.
	Shutdown <-chan struct{}
	// TrustedProxies are the peers whose X-Forwarded-For header is believed. By
	// default there are none, because anyone can set the header.
	TrustedProxies []netip.Prefix
	// InsecureCookies allows login over plain HTTP. For development only.
	InsecureCookies bool

	// disableAuth serves all routes without a session. It is unexported so that
	// only tests of this package, and never a production binary, can set it.
	disableAuth bool
	// scanner replaces the network access of the SNI tools in tests.
	scanner *sniscan.Scanner
}

type server struct {
	Options
	sessions *auth.SessionStore
	cookies  auth.Cookies
	logins   *auth.RateLimiter
	// totpAttempts limits codes and passwords entered in a session, per account.
	totpAttempts *auth.RateLimiter
	scanner      *sniscan.Scanner
	swapMu       sync.Mutex // keeps DNS updates and their audit entries in order
	nodeDNSMu    sync.Mutex // held from choosing the name of a node until the node exists
	mastersMu    sync.Mutex // keeps the coordinator and the stored masters equal
	started      time.Time  // for the uptime
}

// NewHandler returns the HTTP handler for all /api/v1 routes.
func NewHandler(opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Nodes != nil && opts.Routing == nil {
		opts.Routing = NewRoutingService(opts.Store, opts.Nodes, nil, opts.Logger).WithCertificates(opts.Certificates)
	}
	if opts.Metrics == nil {
		opts.Metrics = sysmetrics.New(sysmetrics.Options{})
	}
	s := &server{
		Options:  opts,
		sessions: auth.NewSessionStore(sessionTTL),
		cookies:  auth.Cookies{Insecure: opts.InsecureCookies},
		logins:   auth.NewRateLimiter(loginBurst, loginRefill),

		totpAttempts: auth.NewRateLimiter(loginBurst, loginRefill),

		scanner: opts.scanner,
		started: time.Now(),
	}
	if s.scanner == nil {
		s.scanner = &sniscan.Scanner{}
	}
	guard := auth.Guard{Sessions: s.sessions, Cookies: s.cookies, Deny: s.writeError}
	// Every protected route names its permission below, so the whole access policy
	// can be audited in one place.
	require := func(p auth.Permission, h http.HandlerFunc) http.Handler {
		if opts.disableAuth {
			return h
		}
		return guard.Require(p, h)
	}
	// scoped marks the routes that are also open to admins who are limited to some nodes. Their
	// handlers check the nodes, or show nothing that belongs to the cluster.
	scoped := func(p auth.Permission, h http.HandlerFunc) http.Handler {
		if opts.disableAuth {
			return h
		}
		return guard.RequireScoped(p, h)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.getHealth)
	mux.HandleFunc("POST /api/v1/auth/login", s.login)
	mux.Handle("POST /api/v1/auth/logout", scoped(auth.PermRead, s.logout))
	mux.Handle("GET /api/v1/auth/me", scoped(auth.PermRead, s.getMe))
	// PermRead covers the own session and account, which is all that these can change.
	mux.Handle("GET /api/v1/auth/totp", scoped(auth.PermRead, s.getTOTP))
	mux.Handle("POST /api/v1/auth/totp/setup", scoped(auth.PermRead, s.setupTOTP))
	mux.Handle("POST /api/v1/auth/totp/enable", scoped(auth.PermRead, s.enableTOTP))
	mux.Handle("POST /api/v1/auth/totp/disable", scoped(auth.PermRead, s.disableTOTP))
	mux.Handle("GET /api/v1/admins", require(auth.PermAdmins, s.listAdmins))
	mux.Handle("POST /api/v1/admins", require(auth.PermAdmins, s.createAdmin))
	mux.Handle("PUT /api/v1/admins/{id}", require(auth.PermAdmins, s.updateAdmin))
	mux.Handle("DELETE /api/v1/admins/{id}", require(auth.PermAdmins, s.deleteAdmin))
	mux.Handle("GET /api/v1/audit-logs", require(auth.PermAudit, s.listAuditLogs))
	mux.Handle("GET /api/v1/system/metrics", require(auth.PermRead, s.getSystemMetrics))
	mux.Handle("GET /api/v1/protocols", scoped(auth.PermRead, s.listProtocols))
	mux.Handle("GET /api/v1/users", require(auth.PermRead, s.listUsers))
	mux.Handle("POST /api/v1/users", require(auth.PermWrite, s.createUser))
	mux.Handle("PUT /api/v1/users/{id}", require(auth.PermWrite, s.updateUser))
	mux.Handle("DELETE /api/v1/users/{id}", require(auth.PermDeleteUser, s.deleteUser))
	mux.Handle("POST /api/v1/users/{id}/extend", require(auth.PermWrite, s.extendUser))
	mux.Handle("POST /api/v1/users/bulk-extend", require(auth.PermWrite, s.bulkExtendUsers))
	mux.Handle("GET /api/v1/users/{id}/traffic-history", require(auth.PermRead, s.getTrafficHistory))
	mux.Handle("PUT /api/v1/users/{id}/billing", require(auth.PermWrite, s.updateUserBilling))
	mux.Handle("PUT /api/v1/users/{id}/squads", require(auth.PermWrite, s.updateUserSquads))
	mux.Handle("POST /api/v1/traffic/reset-monthly", require(auth.PermResetTraffic, s.resetMonthlyTraffic))
	mux.Handle("GET /api/v1/billing/settings", require(auth.PermRead, s.getBillingSettings))
	mux.Handle("PUT /api/v1/billing/settings", require(auth.PermWrite, s.updateBillingSettings))
	mux.Handle("GET /api/v1/settings/referrals", require(auth.PermSettings, s.getReferralSettings))
	mux.Handle("PUT /api/v1/settings/referrals", require(auth.PermSettings, s.updateReferralSettings))
	mux.Handle("GET /api/v1/settings/telegram", require(auth.PermRead, s.getTelegramSettings))
	mux.Handle("PUT /api/v1/settings/telegram", require(auth.PermSettings, s.updateTelegramSettings))
	// PermWrite and not PermRead, as earnings of users are no business of viewers.
	mux.Handle("GET /api/v1/referrals/stats", require(auth.PermWrite, s.getReferralStats))
	mux.Handle("POST /api/v1/billing/payments", require(auth.PermWrite, s.createPayment))
	mux.Handle("GET /api/v1/billing/free-requests", require(auth.PermRead, s.listFreeRequests))
	mux.Handle("POST /api/v1/billing/free-requests/{id}/approve", require(auth.PermWrite, s.approveFreeRequest))
	mux.Handle("POST /api/v1/billing/free-requests/{id}/reject", require(auth.PermWrite, s.rejectFreeRequest))
	mux.Handle("POST /api/v1/billing/free-deposit", require(auth.PermWrite, s.createFreeDeposit))
	mux.Handle("GET /api/v1/billing/pending-payments", require(auth.PermRead, s.listPendingPayments))
	mux.Handle("POST /api/v1/billing/pending-payments", require(auth.PermWrite, s.createPendingPayment))
	mux.Handle("POST /api/v1/billing/pending-payments/{id}/approve", require(auth.PermWrite, s.approvePendingPayment))
	mux.Handle("POST /api/v1/billing/pending-payments/{id}/reject", require(auth.PermWrite, s.rejectPendingPayment))
	mux.Handle("GET /api/v1/billing/hoster-drivers", require(auth.PermRead, s.listHosterDrivers))
	mux.Handle("GET /api/v1/billing/hosters", require(auth.PermRead, s.listHosters))
	mux.Handle("POST /api/v1/billing/hosters", require(auth.PermWrite, s.createHoster))
	mux.Handle("PUT /api/v1/billing/hosters/{id}", require(auth.PermWrite, s.updateHoster))
	mux.Handle("DELETE /api/v1/billing/hosters/{id}", require(auth.PermWrite, s.deleteHoster))
	mux.Handle("POST /api/v1/billing/hosters/{id}/sync", require(auth.PermWrite, s.syncHoster))
	mux.Handle("POST /api/v1/billing/downgrade-expired", require(auth.PermWrite, s.downgradeExpired))
	mux.Handle("GET /api/v1/alerts/config", require(auth.PermRead, s.getAlertConfig))
	mux.Handle("PUT /api/v1/alerts/config", require(auth.PermAlerts, s.updateAlertConfig))
	mux.Handle("GET /api/v1/sub-settings", require(auth.PermRead, s.getSubSettings))
	mux.Handle("PUT /api/v1/sub-settings", require(auth.PermWrite, s.updateSubSettings))
	mux.Handle("GET /api/v1/routing-presets", require(auth.PermRead, s.listRoutingPresets))
	mux.Handle("POST /api/v1/routing-presets", require(auth.PermWrite, s.createRoutingPreset))
	mux.Handle("PUT /api/v1/routing-presets/{id}", require(auth.PermWrite, s.updateRoutingPreset))
	mux.Handle("DELETE /api/v1/routing-presets/{id}", require(auth.PermWrite, s.deleteRoutingPreset))
	mux.Handle("GET /api/v1/squads", require(auth.PermRead, s.listSquads))
	mux.Handle("POST /api/v1/squads", require(auth.PermWrite, s.createSquad))
	mux.Handle("PUT /api/v1/squads/{id}", require(auth.PermWrite, s.updateSquad))
	mux.Handle("PUT /api/v1/squads/{id}/speed-limit", require(auth.PermWrite, s.updateSquadSpeed))
	mux.Handle("GET /api/v1/hosts", scoped(auth.PermRead, s.listHosts))
	mux.Handle("GET /api/v1/hosts/health", scoped(auth.PermRead, s.listHostHealth))
	mux.Handle("POST /api/v1/hosts", scoped(auth.PermWrite, s.createHost))
	mux.Handle("DELETE /api/v1/hosts/{id}", scoped(auth.PermWrite, s.hostRoute(s.deleteHost)))
	mux.Handle("PUT /api/v1/hosts/{id}/access-policy", scoped(auth.PermWrite, s.hostRoute(s.updateHostAccess)))
	// Not for limited admins, even for their own relays: the DNS account belongs to the panel and
	// may also hold the records of everything else.
	mux.Handle("POST /api/v1/hosts/{id}/swap-relay-ip", require(auth.PermWrite, s.swapRelayIP))
	mux.Handle("GET /api/v1/speed-tiers", require(auth.PermRead, s.listSpeedTiers))
	mux.Handle("POST /api/v1/speed-tiers", require(auth.PermWrite, s.createSpeedTier))
	mux.Handle("DELETE /api/v1/speed-tiers/{id}", require(auth.PermWrite, s.deleteSpeedTier))
	mux.Handle("GET /api/v1/plans", require(auth.PermRead, s.listPlans))
	mux.Handle("POST /api/v1/plans", require(auth.PermWrite, s.createPlan))
	mux.Handle("DELETE /api/v1/plans/{id}", require(auth.PermWrite, s.deletePlan))
	mux.Handle("GET /api/v1/ledger", require(auth.PermRead, s.getLedger))
	mux.Handle("POST /api/v1/ledger", require(auth.PermWrite, s.createLedgerEntry))
	mux.Handle("GET /api/v1/ledger/servers", require(auth.PermRead, s.listServerCosts))
	mux.Handle("POST /api/v1/ledger/servers", require(auth.PermWrite, s.createServerCost))
	mux.Handle("PUT /api/v1/ledger/servers/{id}", require(auth.PermWrite, s.updateServerCost))
	mux.Handle("DELETE /api/v1/ledger/servers/{id}", require(auth.PermWrite, s.deleteServerCost))
	mux.Handle("POST /api/v1/ledger/servers/{id}/pay", require(auth.PermWrite, s.payServerCost))
	mux.Handle("POST /api/v1/import/dry-run", require(auth.PermImport, s.importUsers(importer.ModeDryRun)))
	mux.Handle("POST /api/v1/import/apply", require(auth.PermImport, s.importUsers(importer.ModeApply)))
	mux.Handle("GET /api/v1/settings/edge-proxy", require(auth.PermRead, s.getEdgeProxy))
	mux.Handle("PUT /api/v1/settings/edge-proxy", require(auth.PermSettings, s.updateEdgeProxy))
	mux.Handle("GET /api/v1/settings/edge-proxy/preview", require(auth.PermRead, s.previewEdgeProxy))
	mux.Handle("GET /api/v1/settings/paths", require(auth.PermSettings, s.getPaths))
	mux.Handle("PUT /api/v1/settings/paths", require(auth.PermSettings, s.updatePaths))
	mux.Handle("GET /api/v1/settings/dns-provisioning", require(auth.PermRead, s.getDNSProvisioning))
	// Reserved for owners, as it stores a credential for the DNS account.
	mux.Handle("PUT /api/v1/settings/dns-provisioning", require(auth.PermSettings, s.updateDNSProvisioning))
	// PermWrite and not PermRead, because viewers have no use for it.
	mux.Handle("GET /api/v1/settings/decoy-site", scoped(auth.PermWrite, s.getDecoySite))
	// Reserved for owners, as the files are published on all nodes. Agents download the archive
	// from the node listener instead; see NewAgentHandler.
	mux.Handle("POST /api/v1/settings/decoy-site", require(auth.PermSettings, s.uploadDecoySite))
	mux.Handle("DELETE /api/v1/settings/decoy-site", require(auth.PermSettings, s.deleteDecoySite))
	// Only IDs and names, which node admins need for access policies.
	mux.Handle("GET /api/v1/access-directory", scoped(auth.PermWrite, s.getAccessDirectory))
	// Changes nothing and tells limited admins no more than the next free number.
	mux.Handle("POST /api/v1/dns/next-subdomain", scoped(auth.PermWrite, s.nextSubdomain))
	// The tools change nothing, but only those who may create hosts need them, and the scanner
	// opens connections in the name of the server.
	mux.Handle("POST /api/v1/tools/generate-keys", scoped(auth.PermWrite, s.generateKeys))
	mux.Handle("POST /api/v1/tools/scan-sni", scoped(auth.PermWrite, s.scanSNI))
	mux.Handle("POST /api/v1/tools/find-sni", scoped(auth.PermWrite, s.findSNI))
	if opts.Webhooks != nil {
		// Reading needs PermWrite too: URLs of receivers often contain access tokens.
		mux.Handle("GET /api/v1/webhooks", require(auth.PermWrite, s.listWebhooks))
		mux.Handle("POST /api/v1/webhooks", require(auth.PermWrite, s.createWebhook))
		mux.Handle("DELETE /api/v1/webhooks/{id}", require(auth.PermWrite, s.deleteWebhook))
	}
	if opts.Nodes != nil {
		mux.Handle("GET /api/v1/cascades", require(auth.PermRead, s.listCascades))
		mux.Handle("POST /api/v1/cascades", require(auth.PermWrite, s.createCascade))
		mux.Handle("DELETE /api/v1/cascades/{id}", require(auth.PermWrite, s.deleteCascade))
		mux.Handle("GET /api/v1/fixed-exits", require(auth.PermRead, s.listFixedExits))
		mux.Handle("POST /api/v1/fixed-exits", require(auth.PermWrite, s.createFixedExit))
		mux.Handle("DELETE /api/v1/fixed-exits/{id}", require(auth.PermWrite, s.deleteFixedExit))
		mux.Handle("GET /api/v1/ai-domains", require(auth.PermRead, s.getAIDomains))
		mux.Handle("PUT /api/v1/ai-domains", require(auth.PermWrite, s.updateAIDomains))
		mux.Handle("GET /api/v1/nodes/{id}/warp", scoped(auth.PermRead, s.nodeRoute(s.getWarp)))
		mux.Handle("PUT /api/v1/nodes/{id}/warp", scoped(auth.PermWrite, s.nodeRoute(s.updateWarp)))
		mux.Handle("PUT /api/v1/nodes/{id}/access-policy", scoped(auth.PermWrite, s.nodeRoute(s.updateNodeAccess)))
		mux.Handle("GET /api/v1/nodes", scoped(auth.PermRead, s.listNodes))
		mux.Handle("POST /api/v1/nodes", scoped(auth.PermWrite, s.createNode))
		mux.Handle("POST /api/v1/nodes/join-tokens", scoped(auth.PermWrite, s.createJoinToken))
		mux.Handle("POST /api/v1/nodes/{id}/restore-bundle", require(auth.PermRestoreNode, s.createRestoreBundle))
		mux.Handle("POST /api/v1/nodes/{id}/probe-peer", scoped(auth.PermWrite, s.nodeRoute(s.probePeer)))
		// Called by new servers, which have no session.
		mux.HandleFunc("POST /api/v1/nodes/join", s.joinNode)
		mux.HandleFunc("GET "+installScriptPath, s.getInstallScript)
		mux.Handle("GET /api/v1/topology", require(auth.PermRead, s.getTopology))
		mux.Handle("GET /api/v1/topology/stream", require(auth.PermRead, s.streamTopology))
		mux.Handle("GET /api/v1/home-networks", require(auth.PermRead, s.listHomeNetworks))
		mux.Handle("POST /api/v1/home-networks", require(auth.PermWrite, s.createHomeNetwork))
		mux.Handle("DELETE /api/v1/home-networks/{id}", require(auth.PermWrite, s.deleteHomeNetwork))
		mux.Handle("GET /api/v1/home-networks/{id}/rules", require(auth.PermRead, s.listAccessRules))
		mux.Handle("POST /api/v1/home-networks/{id}/rules", require(auth.PermWrite, s.createAccessRule))
		mux.Handle("DELETE /api/v1/home-networks/{id}/rules/{rule_id}", require(auth.PermWrite, s.deleteAccessRule))
	}
	if opts.Cluster != nil {
		mux.Handle("GET /api/v1/cluster/masters", require(auth.PermRead, s.listMasters))
		mux.Handle("POST /api/v1/cluster/transfer", require(auth.PermCluster, s.transferLeadership))
		mux.Handle("POST /api/v1/masters", require(auth.PermCluster, s.createMaster))
		mux.Handle("PUT /api/v1/masters/{id}/priority", require(auth.PermCluster, s.updateMasterPriority))
		mux.Handle("DELETE /api/v1/masters/{id}", require(auth.PermCluster, s.deleteMaster))
		// Called by other masters, which have no session.
		mux.HandleFunc("POST /api/v1/masters/join", s.joinMaster)
		mux.HandleFunc("POST /api/v1/masters/heartbeat", s.masterHeartbeat)
	}
	if opts.Proxy != nil {
		mux.Handle("GET /api/v1/settings/proxy", require(auth.PermRead, s.getProxy))
		mux.Handle("PUT /api/v1/settings/proxy", require(auth.PermSettings, s.updateProxy))
	}
	if opts.Certificates != nil {
		mux.Handle("GET /api/v1/certificates", require(auth.PermRead, s.listCertificates))
		mux.Handle("POST /api/v1/certificates", require(auth.PermWrite, s.createCertificate))
		mux.Handle("POST /api/v1/certificates/{id}/renew", require(auth.PermWrite, s.renewCertificate))
		mux.Handle("DELETE /api/v1/certificates/{id}", require(auth.PermDeleteCertificate, s.deleteCertificate))
	}
	if opts.Backups != nil {
		mux.Handle("GET /api/v1/backups", require(auth.PermRead, s.listBackups))
		mux.Handle("POST /api/v1/backups", require(auth.PermWrite, s.createBackup))
		mux.Handle("POST /api/v1/backups/{id}/verify", require(auth.PermRead, s.verifyBackup))
	}
	if opts.Updates != nil {
		mux.Handle("GET /api/v1/system/update", require(auth.PermRead, s.getUpdate))
		mux.Handle("POST /api/v1/system/update/check", require(auth.PermWrite, s.checkUpdate))
		mux.Handle("POST /api/v1/system/update/apply", require(auth.PermUpdatePanel, s.applyUpdate))
	}
	return mux
}

func (s *server) getHealth(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok", "service": "orbita", "version": s.Version,
	})
}

type protocolInfo struct {
	ID             string               `json:"id"`
	DisplayName    string               `json:"display_name"`
	RuntimeKind    protocol.RuntimeKind `json:"runtime_kind"`
	SettingsSchema json.RawMessage      `json:"settings_schema"`
}

func (s *server) listProtocols(w http.ResponseWriter, _ *http.Request) {
	drivers := s.Registry.List()
	out := make([]protocolInfo, 0, len(drivers))
	for _, d := range drivers {
		out = append(out, protocolInfo{d.ID(), d.DisplayName(), d.RuntimeKind(), d.SettingsJSONSchema()})
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *server) listUsers(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.UserInfos())
}

func (s *server) createUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username          string `json:"username"`
		ExpireDays        int    `json:"expire_days"`
		TrafficLimitBytes int64  `json:"traffic_limit_bytes"`
		IsFreePlan        bool   `json:"is_free_plan"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	switch {
	case !validName(req.Username, maxUsernameLength):
		s.writeError(w, http.StatusBadRequest,
			fmt.Sprintf("username must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength))
		return
	case req.ExpireDays < 0 || req.ExpireDays > maxDays:
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("expire_days must be between 0 and %d", maxDays))
		return
	case req.TrafficLimitBytes < 0:
		s.writeError(w, http.StatusBadRequest, "traffic_limit_bytes must not be negative")
		return
	}
	user, err := s.Store.CreateUser(NewUser(req), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, s.Store.UserInfo(user))
}

func (s *server) extendUser(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Days int `json:"days"`
	}
	if !s.readJSON(w, r, &req) || !s.checkDays(w, req.Days) {
		return
	}
	user, err := s.Store.ExtendUser(id, req.Days, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.Store.UserInfo(user))
}

func (s *server) bulkExtendUsers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SquadID string `json:"squad_id"`
		Days    int    `json:"days"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.SquadID) {
		s.writeError(w, http.StatusBadRequest, "squad_id must be a UUID")
		return
	}
	if !s.checkDays(w, req.Days) {
		return
	}
	updated, err := s.Store.BulkExtend(strings.ToLower(req.SquadID), req.Days, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]int{"updated": updated})
}

func (s *server) swapRelayIP(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		NewIP string `json:"new_ip"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	ip, err := wlrelay.ParsePublicIPv4(req.NewIP)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "new_ip "+err.Error())
		return
	}
	host, err := s.Store.Host(id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !host.IsWhitelistRelay {
		s.writeError(w, http.StatusConflict, "host is not an allowlist relay")
		return
	}
	if host.DNSZoneID == "" {
		s.writeError(w, http.StatusConflict, "host has no DNS zone configured")
		return
	}
	if s.DNS == nil {
		s.writeError(w, http.StatusServiceUnavailable, "no DNS provider is configured")
		return
	}

	s.swapMu.Lock()
	defer s.swapMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), dnsTimeout)
	defer cancel()
	err = s.DNS.UpsertARecord(ctx, ports.ARecord{
		Provider: host.DNSProvider,
		ZoneID:   host.DNSZoneID,
		RecordID: host.DNSRecordID,
		Name:     host.Domain,
		IP:       ip,
		TTL:      ports.RelayRecordTTL,
		Proxied:  false,
	})
	if err != nil {
		// Provider errors may contain account details, so only log them.
		s.Logger.Error("relay DNS update failed", "host_id", id, "error", err)
		s.writeError(w, http.StatusBadGateway, "DNS provider rejected the update")
		return
	}
	s.Store.RecordRelaySwap(id, ip, s.actor(r))
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

// validName reports whether a display name is a printableName without markup. The web UI
// escapes names, but they also reach places that Orbita does not control, such as client apps
// and webhook receivers, where "<script>" might be interpreted.
func validName(name string, limit int) bool {
	return printableName(name, limit) && !hasMarkup(name)
}

// hasMarkup reports whether a name contains a character that opens or closes an HTML tag.
func hasMarkup(name string) bool { return strings.ContainsAny(name, "<>") }

// printableName reports whether a name is non-empty, printable, free of
// surrounding spaces and at most limit characters long.
func printableName(name string, limit int) bool {
	return name != "" && utf8.ValidString(name) &&
		utf8.RuneCountInString(name) <= limit &&
		strings.TrimSpace(name) == name &&
		!strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) })
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (s *server) pathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		s.writeError(w, http.StatusBadRequest, "id must be a UUID")
		return "", false
	}
	return strings.ToLower(id), true
}

// checkDays also catches a missing "days" field, which decodes as zero.
func (s *server) checkDays(w http.ResponseWriter, days int) bool {
	if days == 0 || days < -maxDays || days > maxDays {
		s.writeError(w, http.StatusBadRequest,
			fmt.Sprintf("days is required and must be a non-zero integer between -%d and %d", maxDays, maxDays))
		return false
	}
	return true
}

// clientIP returns the address used for rate limiting and the audit log.
func (s *server) clientIP(r *http.Request) string {
	return auth.ClientIP(r, s.TrustedProxies)
}

// readJSON decodes the request body, or writes an error and returns false.
// Requiring a JSON content type also stops browsers from sending cross-site
// form posts without a CORS preflight.
func (s *server) readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !s.requireJSON(w, r) {
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	err := dec.Decode(v)
	if err == nil {
		if _, err = dec.Token(); errors.Is(err, io.EOF) {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
	} else {
		s.writeError(w, http.StatusBadRequest, "request body is not a valid JSON document for this operation")
	}
	return false
}

// requireJSON checks the content type, or writes an error and returns false.
func (s *server) requireJSON(w http.ResponseWriter, r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		s.writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	return true
}

func (s *server) writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, billing.ErrPlanNotFound), errors.Is(err, billing.ErrServerNotFound), errors.Is(err, billing.ErrHosterNotFound), errors.Is(err, webhooks.ErrNotFound),
		errors.Is(err, acme.ErrNotFound), errors.Is(err, backup.ErrNotFound):
		s.writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errConflict), errors.Is(err, errOwnAdmin), errors.Is(err, errEnvAdmin), errors.Is(err, billing.ErrNameTaken), errors.Is(err, billing.ErrDuplicateRef),
		errors.Is(err, billing.ErrFreePlanUsed), errors.Is(err, errDecided), errors.Is(err, errTooManyPending), errors.Is(err, webhooks.ErrTooMany),
		errors.Is(err, acme.ErrBusy), errors.Is(err, acme.ErrTooMany):
		s.writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errInvalidReference), errors.Is(err, errCascadeCycle), errors.Is(err, errInvalidAdmin), errors.Is(err, errInvalidUser),
		errors.Is(err, auth.ErrPasswordTooShort), errors.Is(err, access.ErrInvalid), errors.Is(err, billing.ErrInvalid), errors.Is(err, webhooks.ErrInvalid),
		errors.Is(err, importer.ErrInvalidBundle), errors.Is(err, acme.ErrInvalid), errors.Is(err, netproxy.ErrInvalid):
		s.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, backup.ErrCorrupt):
		s.writeError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		s.Logger.Error("store operation failed", "error", err)
		s.writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *server) writeError(w http.ResponseWriter, status int, message string) {
	s.writeJSON(w, status, map[string]string{"error": message})
}

func (s *server) writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		s.Logger.Error("encode response", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		s.Logger.Debug("write response", "error", err)
	}
}
