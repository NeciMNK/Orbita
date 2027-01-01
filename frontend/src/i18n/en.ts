// English overrides. The key of a message is its English text already, so only a key that should
// read differently on screen belongs here.
import type { MessageKey } from './ru';

export const en: Partial<Record<MessageKey, string>> = { node_admin: 'node admin' };
