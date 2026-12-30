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
  grace_days?: number;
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

export interface SubSettings {
  profile_title: string;
  announce_text?: string;
  support_url?: string;
  web_page_url?: string;
  update_interval_hours: number;
  shuffle_enabled: boolean;
  data_version: number;
}

export type Role = 'owner' | 'operator' | 'viewer';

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
  uplink_bytes: number;
  downlink_bytes: number;
  last_seen_at: string | null;
  created_at: string;
}

/** Either node_id of an existing node or the properties of a new one. */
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
}

export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

export function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

const BASE_URL = '/api/v1';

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
    throw new ApiError(response.status, await readError(response));
  }
  return (await response.json()) as T;
}

// Errors from the panel are {"error": "..."}; a proxy in front may send anything.
async function readError(response: Response): Promise<string> {
  const fallback = `Request failed with status ${response.status}`;
  try {
    const body = (await response.json()) as { error?: unknown } | null;
    return typeof body?.error === 'string' ? body.error : fallback;
  } catch {
    return fallback;
  }
}

function get<T>(path: string, signal?: AbortSignal): Promise<T> {
  return request<T>(path, { signal });
}

function post<T>(path: string, body: unknown): Promise<T> {
  return request<T>(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrfToken() },
    body: JSON.stringify(body),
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

export function listAuditLogs(signal?: AbortSignal): Promise<AuditEntry[]> {
  return get<AuditEntry[]>('/audit-logs?limit=500', signal);
}

export function getHealth(signal?: AbortSignal): Promise<HealthResponse> {
  return get<HealthResponse>('/health', signal);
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

export function extendUser(id: string, body: ExtendUserRequest): Promise<User> {
  return post<User>(`/users/${encodeURIComponent(id)}/extend`, body);
}

export function bulkExtendUsers(body: BulkExtendRequest): Promise<BulkExtendResponse> {
  return post<BulkExtendResponse>('/users/bulk-extend', body);
}

export function getSubSettings(signal?: AbortSignal): Promise<SubSettings> {
  return get<SubSettings>('/sub-settings', signal);
}

export function listNodes(signal?: AbortSignal): Promise<ClusterNode[]> {
  return get<ClusterNode[]>('/nodes', signal);
}

export function createNode(body: NodeSpec): Promise<ClusterNode> {
  return post<ClusterNode>('/nodes', body);
}

export function createJoinToken(body: CreateJoinTokenRequest): Promise<JoinToken> {
  return post<JoinToken>('/nodes/join-tokens', body);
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

export function listRoutingPresets(signal?: AbortSignal): Promise<RoutingPreset[]> {
  return get<RoutingPreset[]>('/routing-presets', signal);
}
