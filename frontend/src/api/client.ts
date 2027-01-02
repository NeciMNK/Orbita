// Typed client for the operations of api/openapi.yaml used by the web UI.
// Keep the types in sync with the schemas there.
import type { JsonSchema } from '../schema/jsonSchema';

export interface HealthResponse {
  status: string;
  service: string;
  version: string;
}

export type RuntimeKind = 'xray_native' | 'sidecar_process' | 'external_plugin';

export interface ProtocolDriverInfo {
  id: string;
  display_name: string;
  runtime_kind: RuntimeKind;
  settings_schema: JsonSchema;
}

export type UserStatus = 'active' | 'disabled' | 'expired' | 'limited';

export interface User {
  id: string;
  username: string;
  vless_uuid: string;
  sub_token: string;
  status: UserStatus;
  /** RFC 3339 timestamp; null or absent means the user never expires. */
  expire_at?: string | null;
  traffic_limit_bytes: number;
  traffic_used_bytes: number;
  is_free_plan?: boolean;
  is_trusted?: boolean;
  is_friend?: boolean;
  is_non_paying?: boolean;
  /** Empty if the user has no plan. */
  plan_id: string;
  grace_days?: number;
  /** Absent if no Telegram account is linked. */
  telegram_id?: number;
  /** Paid verification deposit or referral rewards, which the next paid purchase uses up. */
  credit_cents: number;
  /** Absent without a credit. */
  credit_currency?: string;
  /** User whose invite code created this account; absent if there is none. */
  referred_by_user_id?: string;
  /** Sum of all referral rewards ever granted; absent if there are none. */
  referral_earned_cents?: number;
  squad_ids: string[];
  effective_policy: EffectivePolicy;
  /** True if the user or any of their squads is trusted; is_trusted is the flag of the user alone. */
  effective_is_trusted: boolean;
  /** Note of the admins; the user never sees it. */
  comment: string;
  /** 0 means any number. Both limits are only stored so far. */
  ip_limit: number;
  hwid_limit: number;
  /** Adds to the bound hosts of the squads. If all lists are empty, there is no limit. */
  bound_host_ids: string[];
  /** Proxy URIs that are appended to the link list (format "uri"). */
  external_links: string[];
  /** Subscriptions at other providers, only noted for the admins. */
  external_sub_urls: string[];
}

/** Fields that are left out keep their value; lists are replaced as a whole. */
export interface UpdateUserRequest {
  username?: string;
  status?: 'active' | 'disabled';
  /** RFC 3339; null means never. */
  expire_at?: string | null;
  traffic_limit_bytes?: number;
  /** Moves the current traffic to the history. */
  reset_traffic?: boolean;
  comment?: string;
  ip_limit?: number;
  hwid_limit?: number;
  is_free_plan?: boolean;
  is_trusted?: boolean;
  is_friend?: boolean;
  is_non_paying?: boolean;
  grace_days?: number;
  /** 0 removes the link. */
  telegram_id?: number;
  squad_ids?: string[];
  bound_host_ids?: string[];
  external_links?: string[];
  external_sub_urls?: string[];
  /** The old subscription link stops working at once. */
  regenerate_sub_token?: boolean;
  regenerate_uuid?: boolean;
}

export interface CreateUserRequest {
  username: string;
  expire_days?: number;
  traffic_limit_bytes?: number;
  is_free_plan?: boolean;
}

export interface ExtendUserRequest {
  days: number;
}

export interface BulkExtendRequest {
  squad_id: string;
  days: number;
}

export interface BulkExtendResponse {
  updated?: number;
}

export interface RoutingPreset {
  id: string;
  name: string;
  block_quic_udp443: boolean;
  direct_local_default: boolean;
  regional_profile: string;
  custom_direct_domains?: string[];
  bittorrent_direct: boolean;
}

/**
 * Which Android apps use the tunnel: all of them, all but the listed ones ("exclude", i.e. the
 * listed apps connect directly), or only the listed ones ("include").
 */
export type PerAppMode = 'off' | 'exclude' | 'include';

export interface SubSettings {
  profile_title: string;
  announce_text?: string;
  support_url?: string;
  web_page_url?: string;
  update_interval_hours: number;
  shuffle_enabled: boolean;
  per_app_mode: PerAppMode;
  /** Android package names; without any, the mode has no effect. */
  per_app_packages: string[];
  /** Formats that the server offers. At least one of the first three must be on. */
  enable_uri: boolean;
  /** Xray and Sing-box. */
  enable_json: boolean;
  enable_clash: boolean;
  /** Page for browsers. */
  enable_html: boolean;
  /** Raised by the server on every change of subscription data; read-only. */
  data_version: number;
  /** Files of the certificate issued with apply_to_sub, or empty; read-only. */
  tls_cert_path: string;
  tls_key_path: string;
  /** External base URL of the subscription server, or empty if the panel does not know it; read-only. */
  public_url: string;
  /** Path between public_url and the token, such as "/sub"; read-only. */
  sub_base_path: string;
}

/** Base paths of the panel and of subscription links. */
export interface PathSettings {
  /** Empty if the panel is served from the root. */
  panel_base_path: string;
  sub_base_path: string;
}

/** A preset without its ID, which the server assigns or takes from the path. */
export type RoutingPresetInput = Omit<RoutingPreset, 'id'>;

/** Settings with a card of their own. */
type SeparateSettings = Pick<
  SubSettings,
  'per_app_mode' | 'per_app_packages' | 'enable_uri' | 'enable_json' | 'enable_clash' | 'enable_html'
>;

/**
 * A PUT replaces all settings, so every field is mandatory here. Only the per-app fields and the
 * format switches may be left out: the server then keeps their stored value.
 */
export type SubSettingsInput = Required<
  Omit<SubSettings, keyof SeparateSettings | 'data_version' | 'tls_cert_path' | 'tls_key_path' | 'public_url' | 'sub_base_path'>
> &
  Partial<SeparateSettings>;

/** What a squad decides about the payment and the term of its members. */
export interface SquadPolicy {
  /** Optional and unique, for integrations. */
  slug: string;
  monthly_price_cents: number;
  /** Three-letter code; may be empty without a price. */
  currency: string;
  /** 0 to 100. */
  discount_pct: number;
  /** Members pay nothing, whatever their other squads cost. */
  billing_exempt: boolean;
  hide_billing_ui: boolean;
  /** Suspends the expiry of members until they leave the squad. */
  unlimited_while_member: boolean;
  /** Makes all members trusted users. */
  grants_trusted: boolean;
  /** Extra days after expiry before lockout or downgrade; 0 means none. */
  grace_days: number;
  features: string[];
}

/** What all squads of a user result in together; computed by the server. */
export interface EffectivePolicy {
  billing_exempt: boolean;
  hide_billing: boolean;
  unlimited_while_member: boolean;
  discount_pct: number;
  /** The longest grace period of all squads. */
  grace_days: number;
  effective_price_cents: number;
  currency: string;
  features: string[];
}

export interface Squad extends SquadPolicy {
  id: string;
  name: string;
  /** null means the default routing policy. */
  routing_preset_id: string | null;
  is_default_free: boolean;
  /** Created by the panel itself; it can be edited like any other. */
  is_system: boolean;
  member_count: number;
  /** Hosts for the members; empty means no limit by this squad. Deleted hosts stay in the list. */
  bound_host_ids: string[];
}

export interface CreateSquadRequest extends Partial<SquadPolicy> {
  name: string;
  routing_preset_id?: string | null;
  is_default_free?: boolean;
  user_ids?: string[];
  bound_host_ids?: string[];
}

/** Fields that are left out keep their value; user_ids replaces all members. */
export type UpdateSquadRequest = Partial<CreateSquadRequest>;

/**
 * Who may use a node or host. In the mode "allowlist" a user needs to be listed or to be in a listed
 * squad; empty lists admit nobody. A host and its nodes must all admit the user.
 */
export interface AccessPolicy {
  mode: 'all' | 'allowlist';
  allowed_user_ids: string[];
  allowed_squad_ids: string[];
}

/** Summary of an inbound. The API never returns its key material. */
export interface InboundInfo {
  node_id: string | null;
  tag: string;
  protocol: string;
  listen_port: number;
  network: string;
  security: string;
  /** VLESS encryption with ML-KEM-768 is on. */
  pq_encryption: boolean;
  /** Reality also signs with ML-DSA-65. */
  pq_signature: boolean;
}

export interface Host {
  id: string;
  name: string;
  domain: string;
  port: number;
  weight: number;
  is_whitelist_relay: boolean;
  /** Permanent transit relay, preferred to direct hosts; never set together with is_whitelist_relay. */
  is_transit_relay: boolean;
  /** Node that forwards the traffic; set for relays only. */
  relay_node_id: string | null;
  /** Direct host paired with a relay; null means automatic selection, or none for a transit relay. */
  decoy_host_id: string | null;
  dns_provider: string;
  dns_zone_id: string;
  dns_record_id: string;
  /** Replacements in case the domain itself gets blocked; relays only. */
  standby_domains: string[];
  enabled: boolean;
  /** Inbound that terminates the connection. For a relay it is on the exit node. */
  inbound: InboundInfo;
  access_policy: AccessPolicy;
}

/** Probe result of one allowlist relay, seen from one vantage. */
export interface HostHealth {
  host_id: string;
  probe_vantage: 'master' | 'regional';
  is_healthy: boolean;
  consecutive_failures: number;
  consecutive_successes: number;
  last_rtt_ms: number | null;
  /** Empty after a success. */
  last_error: string;
  checked_at: string;
  /** Whether subscriptions contain the host. */
  in_service: boolean;
  /** Unhealthy but in service, because no other relay is proven to work. */
  kept_by_breaker: boolean;
}

/** Full inbound document; the other fields follow the driver's settings_schema. */
export interface InboundDocument extends Record<string, unknown> {
  protocol: string;
  node_id?: string;
}

export interface CreateHostRequest {
  name: string;
  domain: string;
  port: number;
  weight?: number;
  is_whitelist_relay?: boolean;
  is_transit_relay?: boolean;
  relay_node_id?: string | null;
  decoy_host_id?: string | null;
  dns_provider?: string;
  dns_zone_id?: string;
  dns_record_id?: string;
  standby_domains?: string[];
  enabled?: boolean;
  inbound: InboundDocument;
}

export interface SwapRelayIPRequest {
  /** Public unicast IPv4 address, as it becomes a DNS A record. */
  new_ip: string;
}

export interface StatusResponse {
  status: string;
}

/** A node_admin may write like an operator, but only on the nodes of the account. */
export type Role = 'owner' | 'operator' | 'node_admin' | 'viewer';

export interface LoginRequest {
  username: string;
  password: string;
  totp_code?: string;
}

export interface Session {
  id: string;
  username: string;
  role: Role;
  expires_at: string;
  /** Limits the admin to these nodes; empty means no limit, except for a node_admin. */
  allowed_node_ids: string[];
}

export interface Admin {
  id: string;
  username: string;
  role: Role;
  /** As in Session. */
  allowed_node_ids: string[];
  disabled: boolean;
  totp_enabled: boolean;
  /** Accounts from the environment of the panel ("env") can only be changed on the server. */
  source: 'env' | 'store';
  created_at: string;
}

export interface CreateAdminRequest {
  username: string;
  /** At least 12 characters. */
  password: string;
  role: Role;
  allowed_node_ids: string[];
}

/** Fields that are left out keep their value. The username never changes. */
export type UpdateAdminRequest = Partial<Omit<CreateAdminRequest, 'username'> & { disabled: boolean }>;

/** Second factor of the logged-in admin. It never contains the secret. */
export interface TOTPStatus {
  enabled: boolean;
  /** "env" means ORBITA_ADMIN_TOTP_SECRET, which only the server can remove. */
  source: 'store' | 'env' | 'none';
  issuer: string;
  account: string;
}

/** A secret that takes effect once a code confirms it. It is returned only once. */
export interface TOTPSetup {
  secret: string;
  otpauth_uri: string;
}

export interface AuditEntry {
  id: number;
  admin_id: string;
  admin_username: string;
  action: string;
  resource_type: string;
  resource_id: string;
  payload: Record<string, unknown>;
  ip_address: string;
  created_at: string;
}

export type NodeRole = 'direct' | 'wl_relay' | 'gaming';

export type NodeStatus = 'online' | 'offline' | 'degraded';

export interface NodeSpec {
  name: string;
  /** Host name or IP address; may be empty. */
  address?: string;
  /** Public host name; may be empty. */
  domain?: string;
  /** ISO 3166-1 alpha-2; may be empty. */
  country_code?: string;
  role?: NodeRole;
}

export interface ClusterNode extends Required<NodeSpec> {
  id: string;
  status: NodeStatus;
  /** False until the node has joined with a token. */
  enrolled: boolean;
  cpu_percent: number;
  ram_percent: number;
  /** 0 is idle, 1 is saturated. */
  load_score: number;
  online_users: number;
  desired_config_version: number;
  applied_config_version: number;
  /** Why the node refused the desired config; empty if it did not. */
  config_error: string;
  agent_version: string;
  /** Real IP address of the latest agent connection; empty until the node has joined. */
  remote_ip: string;
  uplink_bytes: number;
  downlink_bytes: number;
  last_seen_at: string | null;
  created_at: string;
  access_policy: AccessPolicy;
}

/** Either node_id of an existing node or the properties of a new one. */
export interface CreateNodeRequest extends NodeSpec {
  /** true assigns the next free name, false never does; if missing, the DNS settings decide. */
  auto_dns?: boolean;
  ip?: string;
  ipv6?: string;
}

export interface CreatedNode extends ClusterNode {
  /** Present if a name was assigned. The warning says why records are missing, else it is empty. */
  dns?: { fqdn: string; records: string[]; warning: string };
}

export interface DNSProvisioning {
  enabled: boolean;
  /** Empty only assigns names. */
  provider: '' | 'cloudflare';
  base_domain: string;
  zone_id: string;
  /** The token itself is never returned. */
  api_token_set: boolean;
  subdomain_template: string;
  proxied: boolean;
}

export interface UpdateDNSProvisioningRequest extends Omit<DNSProvisioning, 'api_token_set'> {
  /** Missing keeps the stored token, empty removes it. */
  api_token?: string;
}

/** The uploaded archive of the decoy site. Without one, all values are empty. */
export interface DecoySite {
  configured: boolean;
  filename: string;
  size_bytes: number;
  sha256: string;
  uploaded_at: string | null;
}

/** Users and squads with nothing but their names, also for admins who may not see the accounts. */
export interface AccessDirectory {
  users: { id: string; username: string }[];
  squads: { id: string; name: string }[];
}

export interface NextSubdomain {
  fqdn: string;
  label: string;
  number: number;
  /** Whether new nodes get a name by default. */
  enabled: boolean;
}

export interface CreateJoinTokenRequest extends Partial<NodeSpec> {
  node_id?: string;
  ttl_minutes?: number;
}

export interface JoinToken {
  /** Shown once; the panel stores only a hash. */
  token: string;
  expires_at: string;
  install_command: string;
}

/** Everything needed to put a new server in the place of a lost node. */
export interface NodeRestoreBundle {
  generated_at: string;
  node: Required<NodeSpec> & { id: string };
  identity: {
    common_name: string;
    /** Null if the node has never joined. */
    cert_issued_at: string | null;
    /** Fingerprint of the cluster CA certificate. */
    ca_sha256: string;
  };
  /** The master sends the config itself after the node has joined. */
  config: { version: number; sha256: string; size_bytes: number };
  master_endpoints: string[];
  /** Contains a single-use token and is shown once. */
  rejoin_command: string;
  expires_at: string;
}

export type OffsiteStatus = 'disabled' | 'unknown' | 'pending' | 'uploaded' | 'failed';

export interface Backup {
  /** Also the file name on the server. */
  id: string;
  created_at: string;
  size_bytes: number;
  sha256: string;
  /** Whether the latest verification since the start of the panel succeeded. */
  verified: boolean;
  offsite: OffsiteStatus;
}

export interface BackupReport {
  id: string;
  schema_version: number;
  sha256: string;
  users: number;
  hosts: number;
  nodes: number;
  certificates: number;
}

export interface TopologyMaster {
  id: string;
  name: string;
  status: string;
  version: string;
  cpu_percent: number;
  ram_percent: number;
}

export interface TopologyLink {
  source: string;
  target: string;
  status: NodeStatus;
}

export interface TopologySnapshot {
  generated_at: string;
  masters: TopologyMaster[];
  nodes: ClusterNode[];
  links: TopologyLink[];
  /** Entry to exit, one per exit of each cascade. */
  cascade_links: TopologyRoute[];
  /** Relay node to the exit node behind it. */
  relay_links: TopologyRoute[];
  /** Empty while AI routing is off. */
  ai_exits: TopologyAIExit[];
  /** Only nodes with WARP enabled. */
  warp_nodes: TopologyWarp[];
  home_networks: TopologyHomeNetwork[];
  /** Election state; the IDs match those in masters. */
  cluster_masters: MasterNode[];
}

export type TunnelType = 'wireguard' | 'openvpn' | 'l2tp_ipsec' | 'ikev2_ipsec';

/** State of the gateway node; it does not prove that the tunnel is up. */
export type HomeNetworkStatus = 'pending' | NodeStatus;

export interface TopologyHomeNetwork {
  id: string;
  name: string;
  node_id: string;
  tunnel_type: TunnelType;
  subnets: string[];
  status: HomeNetworkStatus;
}

/** Only the fields of the chosen tunnel type may be set. */
export interface TunnelConfigInput {
  /** host:port, or only the host for L2TP/IPsec. */
  endpoint: string;
  /** WireGuard; generated by the server if left out. */
  private_key?: string;
  peer_public_key?: string;
  preshared_key?: string;
  addresses?: string[];
  mtu?: number;
  /** OpenVPN. */
  transport?: 'udp' | 'tcp';
  ca_pem?: string;
  client_cert_pem?: string;
  client_key_pem?: string;
  /** L2TP/IPsec and IKEv2/IPsec. */
  username?: string;
  password?: string;
  ipsec_psk?: string;
  local_id?: string;
  remote_id?: string;
}

/** The server never returns the credentials among the parameters. */
export interface TunnelConfig
  extends Omit<TunnelConfigInput, 'private_key' | 'preshared_key' | 'client_key_pem' | 'password' | 'ipsec_psk'> {
  /** WireGuard key of the node, to be entered in the home router. */
  public_key?: string;
}

export interface CreateHomeNetworkRequest {
  name: string;
  node_id: string;
  tunnel_type: TunnelType;
  subnets: string[];
  config: TunnelConfigInput;
}

export interface HomeNetwork extends Omit<CreateHomeNetworkRequest, 'config'> {
  id: string;
  config: TunnelConfig;
  /** Device of an OpenVPN or L2TP tunnel on the node; empty for WireGuard. */
  interface: string;
  status: HomeNetworkStatus;
}

export interface TunnelFile {
  path: string;
  content: string;
}

export interface CreatedHomeNetwork extends HomeNetwork {
  /** To be installed on the node. They contain credentials and are returned only once. */
  files: TunnelFile[];
}

export interface CreateAccessRuleRequest {
  principal_type: 'user' | 'squad';
  principal_id: string;
  /** Networks or single addresses within the subnets of the home network. */
  allowed_cidrs: string[];
}

export interface AccessRule extends CreateAccessRuleRequest {
  id: string;
  home_network_id: string;
}

export type MasterRole = 'leader' | 'standby' | 'witness';

export interface MasterNode {
  id: string;
  name: string;
  /** May be empty. */
  address: string;
  /** The lowest number is preferred. */
  priority: number;
  role: MasterRole;
  replication_lag_ms: number;
  last_heartbeat_at: string | null;
  healthy: boolean;
}

export interface CreateMasterRequest {
  name: string;
  /** Domain or IP address for nodes, optionally with a port. May be empty. */
  address: string;
  role: 'standby' | 'witness';
  /** Required, although it has no meaning for a witness. */
  priority: number;
}

export interface CreatedMaster {
  master: MasterNode;
  /** Works once and is not shown again, like the command that contains it. */
  join_token: string;
  expires_at: string;
  install_command: string;
}

/** A path of user traffic between two nodes. */
export interface TopologyRoute {
  /** ID of the cascade or the relay host. */
  id: string;
  name: string;
  source: string;
  target: string;
  status: NodeStatus;
}

export interface TopologyAIExit {
  node_id: string;
  active: boolean;
}

export interface TopologyWarp {
  node_id: string;
  mode: WarpMode;
}

/** Public part of the internal VLESS+Reality inbound of an exit node. */
export interface ServiceLink {
  exit_node_id: string;
  port: number;
  server_name: string;
  public_key: string;
  short_id: string;
}

export interface Cascade {
  id: string;
  name: string;
  entry_node_id: string;
  exit_node_ids: string[];
  links: ServiceLink[];
}

export type CreateCascadeRequest = Omit<Cascade, 'id' | 'links'>;

/** Exactly one of user_id and squad_id is set. */
export interface FixedExit {
  id: string;
  user_id?: string;
  squad_id?: string;
  exit_node_id: string;
  /** Pins only the traffic to AI domains, like the server choice in the Telegram bot. Absent means all. */
  ai_only?: boolean;
}

export type CreateFixedExitRequest = Omit<FixedExit, 'id'>;

export interface AIDomainConfig {
  enabled: boolean;
  domains: string[];
  /** Exclusive with primary_country; the unused one is empty. */
  primary_node_id: string;
  primary_country: string;
  /** In order of preference. */
  fallback_node_ids: string[];
  /** Exit in use, chosen by the server; null while the feature is off. */
  active_node_id: string | null;
}

export type AIDomainInput = Omit<AIDomainConfig, 'active_node_id'>;

export interface SpeedTier {
  id: string;
  name: string;
  /** Guaranteed rate; 0 means none. */
  min_mbps: number;
  /** Ceiling; 0 means unlimited. */
  max_mbps: number;
}

export type CreateSpeedTierRequest = Omit<SpeedTier, 'id'>;

export type WarpMode = 'all' | 'domains';

export interface WarpConfig {
  node_id: string;
  enabled: boolean;
  mode: WarpMode;
  domains: string[];
  endpoint: string;
  peer_public_key: string;
  addresses: string[];
  /** Client ID of the account: empty or three bytes. */
  reserved: number[];
  mtu: number;
  /** The key itself is never returned. */
  has_private_key: boolean;
}

export type WarpInput = Omit<WarpConfig, 'node_id' | 'has_private_key'> & {
  /** Leave out to keep the stored key. */
  private_key?: string;
};

export interface Plan {
  id: string;
  name: string;
  /** In the minor unit of the currency; 0 for a free plan. */
  price_cents: number;
  /** Three-letter upper-case code. */
  currency: string;
  /** 0 means perpetual; free plans only. */
  duration_days: number;
  /** 0 means unlimited. */
  traffic_limit_bytes: number;
  /** Empty means no speed limit. */
  speed_tier_id: string;
  /** The oldest free plan is the one the Telegram bot issues. */
  is_free_plan: boolean;
}

export type CreatePlanRequest = Omit<Plan, 'id'>;

export type LedgerKind = 'income' | 'expense';

export interface CreateLedgerEntryRequest {
  kind: LedgerKind;
  /** Always positive; the kind gives the direction. */
  amount_cents: number;
  currency: string;
  user_id?: string;
  plan_id?: string;
  note?: string;
}

/** Entries cannot be changed; user_id, plan_id and note may be empty. */
export interface LedgerEntry extends Required<CreateLedgerEntryRequest> {
  id: string;
  created_at: string;
  /** What the client paid, if the entry is a payment; amount_cents is what was received. */
  gross_amount_cents?: number;
  /** Days that came with the payment. */
  term_days?: number;
  /** True for a verification deposit for the free plan. */
  is_deposit?: boolean;
  /** Credit that counted towards the term of this payment. */
  applied_credit_cents?: number;
}

export interface CreatePaymentRequest {
  /** Unique per payment. Repeating a request with the same one books nothing twice. */
  external_ref: string;
  user_id: string;
  plan_id?: string;
  /** What the client paid; decides about the term. */
  amount_cents: number;
  /** What was received after fees; left out, it is amount_cents. */
  net_amount_cents?: number;
  currency: string;
  note?: string;
}

export interface PaymentResult {
  entry: LedgerEntry;
  user: User;
  /** Whether the payment was booked before, so that nothing has changed now. */
  duplicate: boolean;
  /** Credit from a deposit or referral rewards that counted towards the term; 0 if there was none. */
  applied_credit_cents: number;
}

export type BotLanguage = 'ru' | 'en';

export interface TelegramSettings {
  /** With a single language, users are not asked. */
  enabled_languages: BotLanguage[];
  /** Of users who have not chosen one. */
  default_language: BotLanguage;
}

export type FreeRequestStatus = 'pending' | 'approved' | 'rejected';

/** A Telegram user who asks for the free plan. */
export interface FreePlanRequest {
  id: string;
  telegram_id: number;
  /** Telegram name, which its owner can choose freely. */
  note: string;
  status: FreeRequestStatus;
  created_at: string;
  /** Null while the request is pending. */
  decided_at: string | null;
  decided_by: string;
  /** Empty unless approved. */
  user_id: string;
  /** User whose invite code came with the request. */
  invited_by?: string;
}

export interface FreeDepositRequest {
  telegram_id: number;
  /** What the user paid; deducted from the first paid purchase. */
  amount_cents: number;
  /** What was received after fees; left out, it is amount_cents. */
  net_amount_cents?: number;
  currency: string;
  /** Repeating a request with the same one books nothing twice. */
  external_ref?: string;
  note?: string;
}

export type FreeDepositResult = Omit<PaymentResult, 'applied_credit_cents'>;

export interface TermDiscount {
  min_months: number;
  discount_pct: number;
}

/** A server or a domain that is paid regularly. Dates are YYYY-MM-DD. */
export interface ServerCost {
  id: string;
  kind: 'server' | 'domain';
  name: string;
  /** Empty if no node is linked, and always for a domain. */
  node_id: string;
  /** Without any discount. */
  monthly_cost_cents: number;
  currency: string;
  billing_day: number;
  next_payment_date: string;
  /** Last paid day; empty before the first payment. */
  paid_through: string;
  /** 0 before the first payment. */
  last_term_months: number;
  /** Sorted by min_months. */
  term_discounts: TermDiscount[];
}

export type ServerCostRequest = Omit<ServerCost, 'id' | 'last_term_months'>;

export interface ServerTotal {
  currency: string;
  monthly_cents: number;
}

export interface ServerCostList {
  servers: ServerCost[];
  /** One per currency. */
  monthly_totals: ServerTotal[];
}

export interface PayServerRequest {
  months: number;
  payment_date?: string;
  /** Replaces the calculated price. */
  paid_amount_cents?: number;
  note?: string;
}

export type HosterDriverID = 'hetzner' | 'digitalocean' | 'vultr' | 'custom_http';

export interface HosterDriver {
  id: HosterDriverID;
  name: string;
  description: string;
}

/** Except for the token and the default currency, the fields are only used by custom_http. */
export interface HosterConfig {
  /** Write-only. Left out, the stored one is kept. */
  api_token?: string;
  endpoint_url: string;
  http_method: 'GET' | 'POST' | '';
  auth_type: 'bearer' | 'header' | 'query' | 'basic' | 'none' | '';
  auth_header_name: string;
  auth_query_param: string;
  /** Values are read as "***"; sending that back keeps the stored value. */
  extra_headers: Record<string, string>;
  /** Paths are dot-separated, such as data.items.0.price. */
  balance_path: string;
  currency_path: string;
  default_currency: string;
  amount_path: string;
  next_due_path: string;
  invoice_id_path: string;
  amount_unit: 'major' | 'minor' | '';
}

export interface HosterConnectorRequest {
  name: string;
  driver: HosterDriverID;
  enabled: boolean;
  /** Server whose next payment follows the provider; may be empty. */
  linked_server_id: string;
  /** 0 means only on request. */
  sync_interval_hours: number;
  config: Partial<HosterConfig>;
}

/** An account at a hosting provider. */
export interface HosterConnector extends Omit<HosterConnectorRequest, 'config'> {
  id: string;
  config: Omit<HosterConfig, 'api_token'>;
  has_token: boolean;
  last_sync_at: string | null;
  /** Empty before the first sync. */
  last_status: 'ok' | 'error' | '';
  last_error: string;
  /** Null if the provider does not report it. */
  last_balance_cents: number | null;
  currency: string;
}

export interface HosterInvoice {
  external_ref: string;
  server_name: string;
  /** 0 means unknown. */
  amount_cents: number;
  next_due_date: string;
}

export interface HosterSyncReport {
  connector: HosterConnector;
  invoices: HosterInvoice[];
  /** New expenses only; costs that were booked before are not repeated. */
  recorded: LedgerEntry[];
}

export interface LedgerTotal {
  currency: string;
  income_cents: number;
  expense_cents: number;
  net_cents: number;
}

export interface LedgerSummary {
  /** Newest first, limited in number. */
  entries: LedgerEntry[];
  /** Of all entries, one per currency. */
  totals: LedgerTotal[];
  /** Fixed costs of each month, one per currency. */
  monthly_server_costs: ServerTotal[];
}

export const WEBHOOK_EVENTS = [
  'user.created',
  'user.extended',
  'user.expired',
  'user.traffic_exceeded',
  'payment.succeeded',
  'relay.down',
] as const;

export type WebhookEvent = (typeof WEBHOOK_EVENTS)[number];

export interface Webhook {
  id: string;
  url: string;
  events: WebhookEvent[];
}

export interface CreateWebhookRequest {
  url: string;
  events: WebhookEvent[];
  /** At least 16 characters; generated by the server if left out. */
  secret?: string;
}

export interface CreatedWebhook extends Webhook {
  /** HMAC key, returned only once. */
  secret: string;
}

/** What a new Telegram user must do for the free plan. */
export type FreePlanGate = 'none' | 'admin_approval' | 'deposit' | 'either';

export interface BillingSettings {
  auto_downgrade_free: boolean;
  /** For users without a setting of their own; 0 means no reminders. */
  remind_days_before: number;
  free_plan_gate: FreePlanGate;
  /** Above 0 if the gate takes a deposit. */
  free_plan_deposit_cents: number;
  /** May be empty if the gate takes no deposit. */
  free_plan_deposit_currency: string;
}

/** A level of the referral program. Its rates replace the base rates. */
export interface ReferralTier {
  name: string;
  min_referrals: number;
  signup_bonus_cents: number;
  /** 0 to 100. */
  revenue_share_pct: number;
  /** 0 to 100. Without it, the base value applies; 0 turns this share off for the level. */
  sub_referral_pct?: number;
}

export interface ReferralSettings {
  enabled: boolean;
  /** Rates below the first tier. */
  signup_bonus_cents: number;
  revenue_share_pct: number;
  /** Share of what referred users earn through their own referrals; no effect if max_depth is 1. */
  sub_referral_pct: number;
  /** How many referrers in a row are rewarded, 1 to 5; 1 is the direct referrer alone. */
  max_depth: number;
  /** Sorted by min_referrals. */
  tiers: ReferralTier[];
  /** Adds rewards to credit_cents of the referrer. */
  credit_to_balance: boolean;
  /** Of all rewards. Empty until it is set or the first reward decides. */
  currency: string;
}

export interface ReferrerStats {
  user_id: string;
  username: string;
  referral_count: number;
  /** Empty below the first tier. */
  tier_name: string;
  effective_signup_bonus_cents: number;
  effective_revenue_share_pct: number;
  /** 0 while max_depth is 1. */
  effective_sub_referral_pct: number;
  earned_cents: number;
}

export interface ReferralStats {
  enabled: boolean;
  currency: string;
  total_referrals: number;
  total_awarded_cents: number;
  /** Highest earnings first. */
  referrers: ReferrerStats[];
}

/** Limits of a node. A percentage of 0 turns the alert off. */
export interface AlertThresholds {
  cpu_percent: number;
  ram_percent: number;
  hold_seconds: number;
}

/** Sends some alerts to clients, in addition to the admins, who get all of them. */
export interface AlertRoute {
  events: string[];
  squad_ids: string[];
  user_ids: string[];
}

export interface AlertConfig {
  default: AlertThresholds;
  /** By node ID; replaces the default as a whole. */
  nodes: Record<string, AlertThresholds>;
  speed_drop_percent: number;
  speed_recheck_seconds: number;
  routes: AlertRoute[];
}

/** A user to import. The server refuses unknown fields. */
export interface ImportUser {
  username: string;
  vless_uuid: string;
  sub_token: string;
  status?: UserStatus;
  expire_at?: string | null;
  traffic_limit_bytes?: number;
  traffic_used_bytes?: number;
  is_free_plan?: boolean;
  is_trusted?: boolean;
  is_friend?: boolean;
  is_non_paying?: boolean;
  grace_days?: number;
  telegram_id?: number;
}

export interface ImportBundle {
  version: 1;
  users: ImportUser[];
}

export type ImportOutcome = 'create' | 'exists' | 'conflict' | 'invalid';

export interface ImportResult {
  /** Position in the bundle, from 0. */
  index: number;
  username: string;
  outcome: ImportOutcome;
  /** For conflicts and invalid users, else empty. */
  reason: string;
  parity_ok: boolean;
  /** Names of the fields that differ from the bundle. */
  differences: string[];
}

export interface ImportReport {
  mode: 'dry_run' | 'apply';
  total: number;
  /** In a dry run, the number that would be created. */
  created: number;
  existing: number;
  conflicts: number;
  invalid: number;
  /** Whether the subscription of every user in the bundle is the same as before. */
  parity_ok: boolean;
  results: ImportResult[];
}

export type CertificateStatus = 'pending' | 'active' | 'renewing' | 'error';

export interface Certificate {
  id: string;
  domains: string[];
  provider: string;
  dns_zone_id: string;
  email: string;
  staging: boolean;
  auto_renew: boolean;
  /** After a failed renewal this is "error", while the old certificate stays in use. */
  status: CertificateStatus;
  /** Both null until the first success. */
  not_before: string | null;
  not_after: string | null;
  last_error: string;
  /** Paths on the server. */
  cert_path: string;
  key_path: string;
  /** Whether the subscription server uses the certificate after every success. */
  apply_to_sub: boolean;
  created_at: string;
}

export interface CreateCertificateRequest {
  domains: string[];
  dns_zone_id: string;
  /** Leave out to use the token configured on the server. */
  cloudflare_api_token?: string;
  email?: string;
  staging?: boolean;
  auto_renew?: boolean;
  /** Not possible together with staging. */
  apply_to_sub?: boolean;
}

export interface ProxyConfig {
  enabled: boolean;
  /** The password is masked as "***", which stands for the stored one when sent back. */
  url: string;
  no_proxy: string[];
  /** Lets the panel reach Telegram through one of its own nodes. */
  auto_egress_bridge: boolean;
}

/** State of the egress bridge. */
export interface BridgeStatus {
  active: boolean;
  /** Empty unless active. */
  node_name: string;
  /** Null while the bridge is off. */
  last_check: string | null;
  /** Empty if active. */
  last_error: string;
}

/** The setting and the live state of the bridge. */
export interface ProxyStatus extends ProxyConfig {
  bridge_status: BridgeStatus;
}

/** One archived month of a user. */
export interface TrafficPeriod {
  /** YYYY-MM in UTC. */
  period_ym: string;
  upload_bytes: number;
  download_bytes: number;
  /** Higher than the sum of both for imported users, of whom only the total is known. */
  total_bytes: number;
  archived_at: string;
}

export interface TrafficResetResult {
  period_ym: string;
  /** Number of users whose counters were archived. */
  users: number;
}

export interface GenerateKeysRequest {
  /** ID of a built-in protocol. */
  protocol: string;
  /** Shadowsocks only: decides between a key of fitting length and a password. */
  method?: string;
}

/** Random defaults for a new inbound. Only the fields that the protocol uses are present. */
export interface GeneratedKeys {
  protocol: string;
  port: number;
  uuid?: string;
  username?: string;
  password?: string;
  method?: string;
  secret?: string;
  /** X25519 pair, in base64url for Reality and in base64 for WireGuard. */
  private_key?: string;
  public_key?: string;
  preshared_key?: string;
  short_ids?: string[];
  spider_x?: string;
  /** For WebSocket, HTTPUpgrade or XHTTP. */
  path?: string;
  /** For gRPC. */
  service_name?: string;
  /** For mKCP. */
  seed?: string;
  /** AmneziaWG parameters Jc to H4. */
  obfuscation?: Record<string, number>;
}

/**
 * How VLESS clients connect: by resuming an earlier session without a round trip, or always with a
 * full handshake.
 */
export type VLESSRTT = '0rtt' | '1rtt';

export type GeneratePQKeysRequest = { type: 'vless_pq'; rtt: VLESSRTT } | { type: 'mldsa65' };

/** One post-quantum key pair, under the names of the inbound document. */
export interface GeneratedPQKeys {
  type: GeneratePQKeysRequest['type'];
  /** Secret of the server. */
  vless_decryption?: string;
  vless_encryption?: string;
  /** Secret of the server. */
  reality_mldsa65_seed?: string;
  reality_mldsa65_verify?: string;
}

/** Whether a site can serve as Reality target. */
export interface SNIScanResult {
  /** host:port */
  target: string;
  tls13: boolean;
  h2: boolean;
  x25519: boolean;
  cert_valid: boolean;
  issuer: string;
  san_domains: string[];
  /** 0 if there was no connection. */
  latency_ms: number;
  /** TLS 1.3, HTTP/2 and a valid certificate. */
  reality_suitable: boolean;
  /** Why there is no complete result, else empty. */
  error: string;
}

/**
 * Settings of the Nginx front end on ports 443 and 80. Send all of them: the server resets
 * missing ones to their default, except for node_overrides.
 */
export interface EdgeProxySettings {
  /** Default for all nodes, including those that join later. */
  enabled: boolean;
  /** Switches single nodes on or off, by node ID. */
  node_overrides: Record<string, boolean>;
  panel_domain: string;
  sub_domain: string;
  /** Node on the machine of the panel; may be empty. */
  panel_node_id: string;
  cert_file: string;
  key_file: string;
  decoy_domain: string;
  decoy_html: string;
  port80_paths: string[];
  /** Also listen on IPv6. Every server with Nginx must then support IPv6. */
  enable_ipv6: boolean;
}

export interface EdgeProxyProblem {
  /** Host that is not served; empty for other problems. */
  host_id: string;
  name: string;
  message: string;
}

export interface EdgeProxyNode {
  node_id: string;
  name: string;
  /** Whether the settings switch it on. */
  enabled: boolean;
  /** Whether the agent may manage Nginx. */
  nginx_ready: boolean;
  /** Whether Nginx serves the public ports now. */
  active: boolean;
  problems: EdgeProxyProblem[];
}

export interface EdgeProxyStatus extends EdgeProxySettings {
  nodes: EdgeProxyNode[];
}

export interface EdgeProxyPreview {
  /** Empty for the machine of the panel. */
  node_id: string;
  stream_conf: string;
  http_conf: string;
  problems: EdgeProxyProblem[];
}

/** The load of the machine at one point in time. Rates are in bits per second. */
export interface MetricSample {
  timestamp: string;
  cpu_pct: number | null;
  mem_pct: number | null;
  swap_pct: number | null;
  disk_pct: number | null;
  net_tx_bps: number | null;
  net_rx_bps: number | null;
  tcp_sockets: number | null;
  udp_sockets: number | null;
}

/**
 * Telemetry of the panel and its machine. Host values are null where the server cannot read them.
 * Averages and peaks cover the samples in history.
 */
export interface SystemMetrics {
  version: string;
  go_version: string;
  /** Of the panel process. */
  uptime_seconds: number;
  goroutines: number;
  mem_alloc_mb: number;
  /** Also null for the first seconds after a start, as the load is measured between two samples. */
  host_cpu_pct: number | null;
  host_load1: number | null;
  vcpu_count: number;
  cpu_avg_pct: number | null;
  cpu_peak_pct: number | null;
  host_mem_used_pct: number | null;
  host_mem_used_bytes: number | null;
  host_mem_total_bytes: number | null;
  mem_avg_pct: number | null;
  mem_peak_pct: number | null;
  swap_used_pct: number | null;
  swap_used_bytes: number | null;
  /** 0 without swap. */
  swap_total_bytes: number | null;
  swap_avg_pct: number | null;
  swap_peak_pct: number | null;
  disk_used_pct: number | null;
  disk_used_bytes: number | null;
  disk_total_bytes: number | null;
  disk_free_bytes: number | null;
  disk_avg_pct: number | null;
  net_tx_bps: number | null;
  net_rx_bps: number | null;
  /** Since the boot of the machine. */
  net_total_tx_bytes: number | null;
  net_total_rx_bytes: number | null;
  net_avg_tx_bps: number | null;
  net_avg_rx_bps: number | null;
  net_peak_bps: number | null;
  tcp_sockets: number | null;
  udp_sockets: number | null;
  total_sockets: number | null;
  host_uptime_seconds: number | null;
  server_ips: string[];
  history_interval_seconds: number;
  /** Number of samples in a full history. */
  history_capacity: number;
  /** Oldest first. The server records it from its start on. */
  history: MetricSample[];
}

/** Result of the latest search for a new release. */
export interface SystemUpdate {
  current_version: string;
  /** Empty before the first successful check. */
  latest_version: string;
  update_available: boolean;
  release_url: string;
  published_at: string | null;
  /** Markdown, possibly cut. */
  release_notes: string;
  /** Null before the first check. */
  checked_at: string | null;
  /** Why the latest check failed, else empty. */
  last_error: string;
  /** An update is installed, but the old version still runs. */
  restart_required: boolean;
}

export interface SystemUpdateResult {
  status: 'applied_restart_required';
  previous_version: string;
  version: string;
  /** Whether the panel restarts by itself. Otherwise an admin has to do it. */
  restarting: boolean;
}

export class ApiError extends Error {
  readonly status: number;
  readonly totpRequired?: boolean;

  constructor(status: number, message: string, totpRequired?: boolean) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.totpRequired = totpRequired;
  }
}

export function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

declare global {
  interface Window {
    /** Set by the server in index.html if the panel runs below a secret path. */
    __ORBITA_BASE_PATH__?: string;
  }
}

/** Secret path of the panel such as "/k9m2x7p4q1w8", or empty if it is served from the root. */
export const PANEL_BASE_PATH = window.__ORBITA_BASE_PATH__ ?? '';

/** Prefix of all API requests. */
export const BASE_URL = `${PANEL_BASE_PATH}/api/v1`;

// The panel drops the __Host- prefix when it runs with insecure cookies.
const CSRF_COOKIES = ['__Host-orbita_csrf', 'orbita_csrf'];

// Read the cookie for every request instead of caching it, because a login in
// another tab replaces the token.
function csrfToken(): string {
  const cookies = new Map(
    document.cookie.split('; ').map((pair): [string, string] => {
      const separator = pair.indexOf('=');
      return [pair.slice(0, separator), pair.slice(separator + 1)];
    }),
  );
  for (const name of CSRF_COOKIES) {
    const value = cookies.get(name);
    if (value) return value;
  }
  return '';
}

let onUnauthorized: () => void = () => {};

/** Sets the callback for 401 responses, i.e. when the session has ended. */
export function setUnauthorizedHandler(handler: () => void): void {
  onUnauthorized = handler;
}

async function request<T>(path: string, init: RequestInit): Promise<T> {
  const response = await fetch(BASE_URL + path, init);
  if (response.status === 401) {
    onUnauthorized();
  }
  if (!response.ok) {
    const info = await readErrorInfo(response);
    throw new ApiError(response.status, info.message, info.totpRequired);
  }
  return (await response.json()) as T;
}

// Errors from the panel are {"error": "..."}; a proxy in front may send anything.
async function readErrorInfo(response: Response): Promise<{ message: string; totpRequired?: boolean }> {
  const fallback = `Request failed with status ${response.status}`;
  try {
    const body = (await response.json()) as { error?: unknown; totp_required?: unknown } | null;
    return {
      message: typeof body?.error === 'string' ? body.error : fallback,
      totpRequired: body?.totp_required === true,
    };
  } catch {
    return { message: fallback };
  }
}

function get<T>(path: string, signal?: AbortSignal): Promise<T> {
  return request<T>(path, { signal });
}

function send<T>(method: 'POST' | 'PUT', path: string, body: unknown): Promise<T> {
  return request<T>(path, {
    method,
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrfToken() },
    body: JSON.stringify(body),
  });
}

function post<T>(path: string, body: unknown): Promise<T> {
  return send<T>('POST', path, body);
}

function put<T>(path: string, body: unknown): Promise<T> {
  return send<T>('PUT', path, body);
}

// Named "remove" because "delete" is a reserved word. It has no body, but the API
// demands the CSRF token for every method other than GET.
function remove(path: string): Promise<StatusResponse> {
  return request<StatusResponse>(path, {
    method: 'DELETE',
    headers: { 'X-CSRF-Token': csrfToken() },
  });
}

export function login(body: LoginRequest): Promise<Session> {
  return post<Session>('/auth/login', body);
}

export function logout(): Promise<unknown> {
  return post<unknown>('/auth/logout', {});
}

export function getMe(signal?: AbortSignal): Promise<Session> {
  return get<Session>('/auth/me', signal);
}

export function getTOTP(signal?: AbortSignal): Promise<TOTPStatus> {
  return get<TOTPStatus>('/auth/totp', signal);
}

/** Creates a pending secret, which replaces an earlier pending one. */
export function setupTOTP(): Promise<TOTPSetup> {
  return post<TOTPSetup>('/auth/totp/setup', {});
}

/** Turns the pending secret on, given a code made with it. */
export function enableTOTP(code: string): Promise<TOTPStatus> {
  return post<TOTPStatus>('/auth/totp/enable', { code });
}

/** Needs a current code or the password of the admin. */
export function disableTOTP(body: { code: string } | { password: string }): Promise<TOTPStatus> {
  return post<TOTPStatus>('/auth/totp/disable', body);
}

/** Lists all admin accounts. Owners only, like the changes below. */
export function listAdmins(signal?: AbortSignal): Promise<Admin[]> {
  return get<Admin[]>('/admins', signal);
}

export function createAdmin(body: CreateAdminRequest): Promise<Admin> {
  return post<Admin>('/admins', body);
}

/** Changes an account and ends its sessions. */
export function updateAdmin(id: string, body: UpdateAdminRequest): Promise<Admin> {
  return put<Admin>(`/admins/${encodeURIComponent(id)}`, body);
}

export function deleteAdmin(id: string): Promise<StatusResponse> {
  return remove(`/admins/${encodeURIComponent(id)}`);
}

export function listAuditLogs(signal?: AbortSignal): Promise<AuditEntry[]> {
  return get<AuditEntry[]>('/audit-logs?limit=500', signal);
}

export function getHealth(signal?: AbortSignal): Promise<HealthResponse> {
  return get<HealthResponse>('/health', signal);
}

export function getSystemMetrics(signal?: AbortSignal): Promise<SystemMetrics> {
  return get<SystemMetrics>('/system/metrics', signal);
}

/** Returns the cached result and causes no request to GitHub. */
export function getSystemUpdate(signal?: AbortSignal): Promise<SystemUpdate> {
  return get<SystemUpdate>('/system/update', signal);
}

/** Asks GitHub now. Owners and operators only. */
export function checkSystemUpdate(): Promise<SystemUpdate> {
  return post<SystemUpdate>('/system/update/check', {});
}

/** Installs the latest release, which can take minutes. Owners only. */
export function applySystemUpdate(): Promise<SystemUpdateResult> {
  return post<SystemUpdateResult>('/system/update/apply', {});
}

export function listProtocols(signal?: AbortSignal): Promise<ProtocolDriverInfo[]> {
  return get<ProtocolDriverInfo[]>('/protocols', signal);
}

export function listUsers(signal?: AbortSignal): Promise<User[]> {
  return get<User[]>('/users', signal);
}

export function createUser(body: CreateUserRequest): Promise<User> {
  return post<User>('/users', body);
}

export function updateUser(id: string, body: UpdateUserRequest): Promise<User> {
  return put<User>(`/users/${encodeURIComponent(id)}`, body);
}

/** Deletes a user with everything that refers to them, except for ledger entries. Owners only. */
export function deleteUser(id: string): Promise<StatusResponse> {
  return remove(`/users/${encodeURIComponent(id)}`);
}

export function extendUser(id: string, body: ExtendUserRequest): Promise<User> {
  return post<User>(`/users/${encodeURIComponent(id)}/extend`, body);
}

export function bulkExtendUsers(body: BulkExtendRequest): Promise<BulkExtendResponse> {
  return post<BulkExtendResponse>('/users/bulk-extend', body);
}

export function getSubSettings(signal?: AbortSignal): Promise<SubSettings> {
  return get<SubSettings>('/sub-settings', signal);
}

/** Replaces all settings and returns them with the raised data_version. */
export function updateSubSettings(body: SubSettingsInput): Promise<SubSettings> {
  return put<SubSettings>('/sub-settings', body);
}

export function listHosts(signal?: AbortSignal): Promise<Host[]> {
  return get<Host[]>('/hosts', signal);
}

/** Lists relays only, and only those probed since the panel started. */
export function listHostHealth(signal?: AbortSignal): Promise<HostHealth[]> {
  return get<HostHealth[]>('/hosts/health', signal);
}

export function createHost(body: CreateHostRequest): Promise<Host> {
  return post<Host>('/hosts', body);
}

/** Deletes a host. Relays that used it as decoy return to automatic selection. */
export function deleteHost(id: string): Promise<StatusResponse> {
  return remove(`/hosts/${encodeURIComponent(id)}`);
}

export function updateHostAccess(id: string, body: AccessPolicy): Promise<Host> {
  return put<Host>(`/hosts/${encodeURIComponent(id)}/access-policy`, body);
}

/** Points the DNS A record of a relay to a new address. */
export function swapRelayIP(id: string, body: SwapRelayIPRequest): Promise<StatusResponse> {
  return post<StatusResponse>(`/hosts/${encodeURIComponent(id)}/swap-relay-ip`, body);
}

export function listSquads(signal?: AbortSignal): Promise<Squad[]> {
  return get<Squad[]>('/squads', signal);
}

export function createSquad(body: CreateSquadRequest): Promise<Squad> {
  return post<Squad>('/squads', body);
}

export function updateSquad(id: string, body: UpdateSquadRequest): Promise<Squad> {
  return put<Squad>(`/squads/${encodeURIComponent(id)}`, body);
}

/** Makes the user a member of exactly these squads; an empty list removes all. */
export function updateUserSquads(id: string, squadIds: string[]): Promise<User> {
  return put<User>(`/users/${encodeURIComponent(id)}/squads`, { squad_ids: squadIds });
}

export function listNodes(signal?: AbortSignal): Promise<ClusterNode[]> {
  return get<ClusterNode[]>('/nodes', signal);
}

export function createNode(body: CreateNodeRequest): Promise<CreatedNode> {
  return post<CreatedNode>('/nodes', body);
}

/** Previews the next free name of a country without reserving it. */
export function nextSubdomain(countryCode: string): Promise<NextSubdomain> {
  return post<NextSubdomain>('/dns/next-subdomain', { country_code: countryCode });
}

export function getDNSProvisioning(signal?: AbortSignal): Promise<DNSProvisioning> {
  return get<DNSProvisioning>('/settings/dns-provisioning', signal);
}

/** Replaces the settings. Owners only. */
export function updateDNSProvisioning(body: UpdateDNSProvisioningRequest): Promise<DNSProvisioning> {
  return put<DNSProvisioning>('/settings/dns-provisioning', body);
}

export function getDecoySite(signal?: AbortSignal): Promise<DecoySite> {
  return get<DecoySite>('/settings/decoy-site', signal);
}

/** Replaces the archive. Nodes deploy it by themselves. Owners only. */
export function uploadDecoySite(file: File): Promise<DecoySite> {
  const body = new FormData();
  body.append('file', file);
  // Without a Content-Type, because only the browser knows the boundary of the form.
  return request<DecoySite>('/settings/decoy-site', { method: 'POST', headers: { 'X-CSRF-Token': csrfToken() }, body });
}

/** Deletes the archive. Nodes keep what they have deployed. Owners only. */
export function deleteDecoySite(): Promise<StatusResponse> {
  return remove('/settings/decoy-site');
}

export function getAccessDirectory(signal?: AbortSignal): Promise<AccessDirectory> {
  return get<AccessDirectory>('/access-directory', signal);
}

export function updateNodeAccess(id: string, body: AccessPolicy): Promise<ClusterNode> {
  return put<ClusterNode>(`/nodes/${encodeURIComponent(id)}/access-policy`, body);
}

export function createJoinToken(body: CreateJoinTokenRequest): Promise<JoinToken> {
  return post<JoinToken>('/nodes/join-tokens', body);
}

/** Describes a node and creates a command that joins its replacement. Owners only. */
export function createRestoreBundle(id: string): Promise<NodeRestoreBundle> {
  return post<NodeRestoreBundle>(`/nodes/${encodeURIComponent(id)}/restore-bundle`, {});
}

/** Newest first. */
export function listBackups(signal?: AbortSignal): Promise<Backup[]> {
  return get<Backup[]>('/backups', signal);
}

export function createBackup(): Promise<Backup> {
  return post<Backup>('/backups', {});
}

/** Checks a backup on the server. A damaged one is reported as an error. */
export function verifyBackup(id: string): Promise<BackupReport> {
  return post<BackupReport>(`/backups/${encodeURIComponent(id)}/verify`, {});
}

export function getTopology(signal?: AbortSignal): Promise<TopologySnapshot> {
  return get<TopologySnapshot>('/topology', signal);
}

/**
 * Opens the live topology stream. EventSource sends the session cookie by
 * itself, as the API has the same origin. The caller must close it.
 */
export function openTopologyStream(): EventSource {
  return new EventSource(`${BASE_URL}/topology/stream`);
}

export function listCascades(signal?: AbortSignal): Promise<Cascade[]> {
  return get<Cascade[]>('/cascades', signal);
}

export function createCascade(body: CreateCascadeRequest): Promise<Cascade> {
  return post<Cascade>('/cascades', body);
}

export function deleteCascade(id: string): Promise<StatusResponse> {
  return remove(`/cascades/${encodeURIComponent(id)}`);
}

export function listFixedExits(signal?: AbortSignal): Promise<FixedExit[]> {
  return get<FixedExit[]>('/fixed-exits', signal);
}

export function createFixedExit(body: CreateFixedExitRequest): Promise<FixedExit> {
  return post<FixedExit>('/fixed-exits', body);
}

export function deleteFixedExit(id: string): Promise<StatusResponse> {
  return remove(`/fixed-exits/${encodeURIComponent(id)}`);
}

export function getAIDomains(signal?: AbortSignal): Promise<AIDomainConfig> {
  return get<AIDomainConfig>('/ai-domains', signal);
}

export function updateAIDomains(body: AIDomainInput): Promise<AIDomainConfig> {
  return put<AIDomainConfig>('/ai-domains', body);
}

export function listSpeedTiers(signal?: AbortSignal): Promise<SpeedTier[]> {
  return get<SpeedTier[]>('/speed-tiers', signal);
}

export function createSpeedTier(body: CreateSpeedTierRequest): Promise<SpeedTier> {
  return post<SpeedTier>('/speed-tiers', body);
}

export function deleteSpeedTier(id: string): Promise<StatusResponse> {
  return remove(`/speed-tiers/${encodeURIComponent(id)}`);
}

/** Returns the defaults for a node that was never configured. */
export function getWarp(nodeId: string, signal?: AbortSignal): Promise<WarpConfig> {
  return get<WarpConfig>(`/nodes/${encodeURIComponent(nodeId)}/warp`, signal);
}

/** Replaces the whole setting except for an omitted private key. */
export function updateWarp(nodeId: string, body: WarpInput): Promise<WarpConfig> {
  return put<WarpConfig>(`/nodes/${encodeURIComponent(nodeId)}/warp`, body);
}

export function listHomeNetworks(signal?: AbortSignal): Promise<HomeNetwork[]> {
  return get<HomeNetwork[]>('/home-networks', signal);
}

export function createHomeNetwork(body: CreateHomeNetworkRequest): Promise<CreatedHomeNetwork> {
  return post<CreatedHomeNetwork>('/home-networks', body);
}

/** Deletes a home network together with its access rules. */
export function deleteHomeNetwork(id: string): Promise<StatusResponse> {
  return remove(`/home-networks/${encodeURIComponent(id)}`);
}

export function listAccessRules(networkId: string, signal?: AbortSignal): Promise<AccessRule[]> {
  return get<AccessRule[]>(`/home-networks/${encodeURIComponent(networkId)}/rules`, signal);
}

export function createAccessRule(networkId: string, body: CreateAccessRuleRequest): Promise<AccessRule> {
  return post<AccessRule>(`/home-networks/${encodeURIComponent(networkId)}/rules`, body);
}

export function deleteAccessRule(networkId: string, ruleId: string): Promise<StatusResponse> {
  return remove(`/home-networks/${encodeURIComponent(networkId)}/rules/${encodeURIComponent(ruleId)}`);
}

export function listPlans(signal?: AbortSignal): Promise<Plan[]> {
  return get<Plan[]>('/plans', signal);
}

export function createPlan(body: CreatePlanRequest): Promise<Plan> {
  return post<Plan>('/plans', body);
}

/** Deletes a plan. Users and ledger entries stay as they are. */
export function deletePlan(id: string): Promise<StatusResponse> {
  return remove(`/plans/${encodeURIComponent(id)}`);
}

export function getLedger(signal?: AbortSignal): Promise<LedgerSummary> {
  return get<LedgerSummary>('/ledger?limit=1000', signal);
}

/** Books an entry. It does not extend the user. */
export function createLedgerEntry(body: CreateLedgerEntryRequest): Promise<LedgerEntry> {
  return post<LedgerEntry>('/ledger', body);
}

/** Books a payment of a client and extends the subscription. */
export function createPayment(body: CreatePaymentRequest): Promise<PaymentResult> {
  return post<PaymentResult>('/billing/payments', body);
}

export function listServerCosts(signal?: AbortSignal): Promise<ServerCostList> {
  return get<ServerCostList>('/ledger/servers', signal);
}

export function createServerCost(body: ServerCostRequest): Promise<ServerCost> {
  return post<ServerCost>('/ledger/servers', body);
}

export function updateServerCost(id: string, body: ServerCostRequest): Promise<ServerCost> {
  return put<ServerCost>(`/ledger/servers/${encodeURIComponent(id)}`, body);
}

/** Deletes a server cost. Its payments stay in the ledger. */
export function deleteServerCost(id: string): Promise<StatusResponse> {
  return remove(`/ledger/servers/${encodeURIComponent(id)}`);
}

/** Books a payment for a server as an expense and moves its next payment. */
export function payServerCost(id: string, body: PayServerRequest): Promise<{ server: ServerCost; entry: LedgerEntry }> {
  return post(`/ledger/servers/${encodeURIComponent(id)}/pay`, body);
}

export function listHosterDrivers(signal?: AbortSignal): Promise<HosterDriver[]> {
  return get<HosterDriver[]>('/billing/hoster-drivers', signal);
}

export function listHosters(signal?: AbortSignal): Promise<HosterConnector[]> {
  return get<HosterConnector[]>('/billing/hosters', signal);
}

export function createHoster(body: HosterConnectorRequest): Promise<HosterConnector> {
  return post<HosterConnector>('/billing/hosters', body);
}

/** Replaces the settings. The token is kept if it is left out and the host stays the same. */
export function updateHoster(id: string, body: HosterConnectorRequest): Promise<HosterConnector> {
  return put<HosterConnector>(`/billing/hosters/${encodeURIComponent(id)}`, body);
}

/** Deletes a connector. Its expenses stay in the ledger. */
export function deleteHoster(id: string): Promise<StatusResponse> {
  return remove(`/billing/hosters/${encodeURIComponent(id)}`);
}

/** Asks the provider now. A failure of the provider is reported in last_status, not as an error. */
export function syncHoster(id: string): Promise<HosterSyncReport> {
  return post<HosterSyncReport>(`/billing/hosters/${encodeURIComponent(id)}/sync`, {});
}

export function getTelegramSettings(signal?: AbortSignal): Promise<TelegramSettings> {
  return get<TelegramSettings>('/settings/telegram', signal);
}

/** Owner only. A running bot follows at once. */
export function updateTelegramSettings(body: TelegramSettings): Promise<TelegramSettings> {
  return put<TelegramSettings>('/settings/telegram', body);
}

export function getBillingSettings(signal?: AbortSignal): Promise<BillingSettings> {
  return get<BillingSettings>('/billing/settings', signal);
}

/** Replaces all billing settings. */
export function updateBillingSettings(body: BillingSettings): Promise<BillingSettings> {
  return put<BillingSettings>('/billing/settings', body);
}

/** Owner only. */
export function getReferralSettings(signal?: AbortSignal): Promise<ReferralSettings> {
  return get<ReferralSettings>('/settings/referrals', signal);
}

/** Owner only. The answer has the tiers in order. */
export function updateReferralSettings(body: ReferralSettings): Promise<ReferralSettings> {
  return put<ReferralSettings>('/settings/referrals', body);
}

/** Owner and operator. */
export function getReferralStats(signal?: AbortSignal): Promise<ReferralStats> {
  return get<ReferralStats>('/referrals/stats', signal);
}

/** Lists the requests for the free plan, newest first. */
export function listFreeRequests(signal?: AbortSignal): Promise<FreePlanRequest[]> {
  return get<FreePlanRequest[]>('/billing/free-requests', signal);
}

/** Issues the free plan to the Telegram user of a request. */
export function approveFreeRequest(id: string): Promise<{ user: User; request: FreePlanRequest }> {
  return post(`/billing/free-requests/${encodeURIComponent(id)}/approve`, {});
}

export function rejectFreeRequest(id: string): Promise<FreePlanRequest> {
  return post<FreePlanRequest>(`/billing/free-requests/${encodeURIComponent(id)}/reject`, {});
}

/** Books a verification deposit and issues the free plan. */
export function confirmFreeDeposit(body: FreeDepositRequest): Promise<FreeDepositResult> {
  return post<FreeDepositResult>('/billing/free-deposit', body);
}

export function getAlertConfig(signal?: AbortSignal): Promise<AlertConfig> {
  return get<AlertConfig>('/alerts/config', signal);
}

/** Replaces the whole configuration. Owners only. */
export function updateAlertConfig(body: AlertConfig): Promise<AlertConfig> {
  return put<AlertConfig>('/alerts/config', body);
}

/** Predicts the result of an import without changing anything. Owners only. */
export function importDryRun(bundle: ImportBundle): Promise<ImportReport> {
  return post<ImportReport>('/import/dry-run', bundle);
}

/**
 * Imports the users that can be created. Existing users are never changed, so the request can be
 * repeated. Owners only.
 */
export function importApply(bundle: ImportBundle): Promise<ImportReport> {
  return post<ImportReport>('/import/apply', bundle);
}

/** Owners and operators only, as the URLs may contain tokens. */
export function listWebhooks(signal?: AbortSignal): Promise<Webhook[]> {
  return get<Webhook[]>('/webhooks', signal);
}

export function createWebhook(body: CreateWebhookRequest): Promise<CreatedWebhook> {
  return post<CreatedWebhook>('/webhooks', body);
}

export function deleteWebhook(id: string): Promise<StatusResponse> {
  return remove(`/webhooks/${encodeURIComponent(id)}`);
}

export function listMasters(signal?: AbortSignal): Promise<MasterNode[]> {
  return get<MasterNode[]>('/cluster/masters', signal);
}

/** Registers a master and returns its install command. Owners only, while all masters are online. */
export function createMaster(body: CreateMasterRequest): Promise<CreatedMaster> {
  return post<CreatedMaster>('/masters', body);
}

/** Changes the rank in the election. Owners only, while all masters are online. */
export function updateMasterPriority(id: string, priority: number): Promise<MasterNode> {
  return put<MasterNode>(`/masters/${encodeURIComponent(id)}/priority`, { priority });
}

/** Removes a master other than the leader and revokes its credential. Owners only. */
export function deleteMaster(id: string): Promise<StatusResponse> {
  return remove(`/masters/${encodeURIComponent(id)}`);
}

/** Makes a healthy standby the leader. Owners only. */
export function transferLeadership(targetId: string): Promise<MasterNode> {
  return post<MasterNode>('/cluster/transfer', { target_id: targetId });
}

export function listCertificates(signal?: AbortSignal): Promise<Certificate[]> {
  return get<Certificate[]>('/certificates', signal);
}

/** Starts issuing in the background; follow the status with listCertificates. */
export function createCertificate(body: CreateCertificateRequest): Promise<Certificate> {
  return post<Certificate>('/certificates', body);
}

/** Starts a renewal in the background. */
export function renewCertificate(id: string): Promise<Certificate> {
  return post<Certificate>(`/certificates/${encodeURIComponent(id)}/renew`, {});
}

/** Deletes a certificate with its files. Owners only. */
export function deleteCertificate(id: string): Promise<StatusResponse> {
  return remove(`/certificates/${encodeURIComponent(id)}`);
}

/** Owners only, because the path of the panel is a secret. */
export function getPaths(signal?: AbortSignal): Promise<PathSettings> {
  return get<PathSettings>('/settings/paths', signal);
}

/** Applies at once: after a change of the panel path, this page can no longer reach the API. Owners only. */
export function updatePaths(body: PathSettings): Promise<PathSettings> {
  return put<PathSettings>('/settings/paths', body);
}

export function getProxyConfig(signal?: AbortSignal): Promise<ProxyStatus> {
  return get<ProxyStatus>('/settings/proxy', signal);
}

/** Replaces the setting, which applies at once; the bridge follows within seconds. Owners only. */
export function updateProxyConfig(body: ProxyConfig): Promise<ProxyStatus> {
  return put<ProxyStatus>('/settings/proxy', body);
}

/** Newest month first. The current month is only added when it ends or is reset. */
export function getTrafficHistory(userId: string, signal?: AbortSignal): Promise<TrafficPeriod[]> {
  return get<TrafficPeriod[]>(`/users/${encodeURIComponent(userId)}/traffic-history`, signal);
}

/** Archives and zeroes the counters of all users. Owners only. */
export function resetMonthlyTraffic(): Promise<TrafficResetResult> {
  return post<TrafficResetResult>('/traffic/reset-monthly', {});
}

/** Returns fresh secrets, which the server does not store. */
export function generateKeys(body: GenerateKeysRequest): Promise<GeneratedKeys> {
  return post<GeneratedKeys>('/tools/generate-keys', body);
}

/** Returns a fresh post-quantum key pair, which the server does not store. */
export function generatePQKeys(body: GeneratePQKeysRequest): Promise<GeneratedPQKeys> {
  return post<GeneratedPQKeys>('/tools/generate-keys', body);
}

/** Tests one site from the panel. The port defaults to 443. */
export function scanSNI(target: string): Promise<SNIScanResult> {
  return post<SNIScanResult>('/tools/scan-sni', { target });
}

/** Tests the candidates, or a built-in list without any. The best come first. */
export function findSNI(candidates: string[] = []): Promise<SNIScanResult[]> {
  return post<SNIScanResult[]>('/tools/find-sni', { candidates });
}

export function getEdgeProxy(signal?: AbortSignal): Promise<EdgeProxyStatus> {
  return get<EdgeProxyStatus>('/settings/edge-proxy', signal);
}

/** Replaces the settings. Nodes follow within some seconds. Owners only. */
export function updateEdgeProxy(body: EdgeProxySettings): Promise<EdgeProxyStatus> {
  return put<EdgeProxyStatus>('/settings/edge-proxy', body);
}

/** Renders the saved settings without applying them. An empty ID means the machine of the panel. */
export function previewEdgeProxy(nodeId: string, signal?: AbortSignal): Promise<EdgeProxyPreview> {
  const query = nodeId === '' ? '' : `?node_id=${encodeURIComponent(nodeId)}`;
  return get<EdgeProxyPreview>(`/settings/edge-proxy/preview${query}`, signal);
}

export function listRoutingPresets(signal?: AbortSignal): Promise<RoutingPreset[]> {
  return get<RoutingPreset[]>('/routing-presets', signal);
}

export function createRoutingPreset(body: RoutingPresetInput): Promise<RoutingPreset> {
  return post<RoutingPreset>('/routing-presets', body);
}

/** Replaces the preset; a field left out would return to its default. */
export function updateRoutingPreset(id: string, body: RoutingPresetInput): Promise<RoutingPreset> {
  return put<RoutingPreset>(`/routing-presets/${encodeURIComponent(id)}`, body);
}

/** Deletes a preset. Squads that used it return to the default policy. */
export function deleteRoutingPreset(id: string): Promise<StatusResponse> {
  return remove(`/routing-presets/${encodeURIComponent(id)}`);
}
