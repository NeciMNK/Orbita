// Shares the logged-in admin with all pages. App provides the value after it has
// loaded /auth/me. Role checks in the UI only hide controls that would fail; the
// API enforces the permissions.
import { createContext, useContext } from 'react';
import type { Session } from '../api/client';

export const SessionContext = createContext<Session | null>(null);

/** Returns the current session. Use it only below App's SessionContext. */
export function useSession(): Session {
  const session = useContext(SessionContext);
  if (!session) {
    throw new Error('useSession was called outside of a session');
  }
  return session;
}

/** Whether the admin may do what is reserved for owners, such as moving the leadership. */
export function isOwner(session: Session): boolean {
  return session.role === 'owner';
}

/** Whether the admin may change resources and read the audit log. */
export function canWrite(session: Session): boolean {
  return session.role === 'owner' || session.role === 'operator';
}
