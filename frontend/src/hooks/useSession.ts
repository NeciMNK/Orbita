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

/** Whether the account is limited to some nodes. The API then refuses everything but nodes and hosts. */
export function isScoped(session: Session): boolean {
  return session.role === 'node_admin' || session.allowed_node_ids.length > 0;
}

/** Whether the admin may change resources of the whole cluster and read the audit log. */
export function canWrite(session: Session): boolean {
  return canWriteNodes(session) && !isScoped(session);
}

/** Whether the admin may add nodes. A node_admin then owns them; other lists of nodes do not grow. */
export function canAddNodes(session: Session): boolean {
  return canWrite(session) || session.role === 'node_admin';
}

/** Whether the admin may change the nodes and hosts that the API lists, which are only the own ones. */
export function canWriteNodes(session: Session): boolean {
  return session.role !== 'viewer';
}
