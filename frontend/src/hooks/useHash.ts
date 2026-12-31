// The current page lives in the URL hash as "#page" or "#page/section", so that reload, bookmarks
// and the back button work without a router library.
import { useSyncExternalStore } from 'react';

function subscribe(onChange: () => void) {
  window.addEventListener('hashchange', onChange);
  return () => window.removeEventListener('hashchange', onChange);
}

function read(): string {
  return window.location.hash.slice(1);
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
