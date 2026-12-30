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

async function request<T>(path: string, init: RequestInit): Promise<T> {
  const response = await fetch(BASE_URL + path, init);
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
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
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

export function listRoutingPresets(signal?: AbortSignal): Promise<RoutingPreset[]> {
  return get<RoutingPreset[]>('/routing-presets', signal);
}
