// Colors of the user states, shared by the table and the details of a user.
import type { UserStatus } from '../api/client';

export const USER_STATUS_COLORS: Record<UserStatus, string> = {
  active: 'success',
  expired: 'error',
  limited: 'warning',
  disabled: 'default',
};
