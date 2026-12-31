// The current page lives in the URL hash as "#page" or "#page/section", so that reload, bookmarks
// and the back button work without a router library.
import { useSyncExternalStore } from 'react';

/**
 * Addresses whose content has moved into a submenu, so that old bookmarks keep working. A page with
 * a submenu has no content of its own and leads to its first section.
 */
const MOVED = new Map([
  ['certificates', 'settings/certificates'],
  ['certificates/edge-proxy', 'settings/panel'],
  ['certificates/outbound-proxy', 'settings/panel'],
  ['cluster/backups', 'settings/backups'],
  ['protocols', 'xray/advanced'],
  ['settings', 'settings/panel'],
  ['settings/edge-proxy', 'settings/panel'],
  ['settings/proxy', 'settings/panel'],
  ['settings/subscriptions', 'settings/subscription'],
  ['settings/updates', 'settings/panel'],
  ['subscriptions', 'settings/subscription'],
  ['subscriptions/presets', 'xray/dns'],
  ['xray', 'xray/basic'],
  ['xray-config', 'xray/basic'],
]);

function subscribe(onChange: () => void) {
  window.addEventListener('hashchange', onChange);
  return () => window.removeEventListener('hashchange', onChange);
}

function read(): string {
  const target = window.location.hash.slice(1);
  return MOVED.get(target) ?? target;
}

/** Returns page and section; both are empty strings if absent. */
export function useHash(): { page: string; section: string } {
  const [page = '', section = ''] = useSyncExternalStore(subscribe, read).split('/');
  return { page, section };
}

/** Opens a page, given as "page" or "page/section". */
export function navigate(target: string): void {
  window.location.hash = target;
}
