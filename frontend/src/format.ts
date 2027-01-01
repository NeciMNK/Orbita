// Text formatting shared by several pages.

/** Formats a byte count with binary units, for example "1.5 GiB". */
export function formatBytes(bytes: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${Number(value.toFixed(2))} ${units[unit]}`;
}

/** Formats a transfer rate with decimal units, as usual for networks, for example "12.5 Mbit/s". */
export function formatBitrate(bitsPerSecond: number): string {
  const units = ['bit/s', 'kbit/s', 'Mbit/s', 'Gbit/s', 'Tbit/s'];
  let value = bitsPerSecond;
  let unit = 0;
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000;
    unit++;
  }
  return `${Number(value.toFixed(unit === 0 ? 0 : 1))} ${units[unit]}`;
}

/** Formats an amount in hundredths of a currency, for example "12.50 EUR". */
export function formatMoney(cents: number, currency: string): string {
  return `${(cents / 100).toFixed(2)} ${currency}`;
}

/**
 * Address of a node for display. The IP address of the agent connection is added if it differs, and
 * replaces an address that nobody entered. Empty if neither is known.
 */
export function formatNodeAddress({ address, remote_ip: remoteIP }: { address: string; remote_ip: string }): string {
  return address && remoteIP && address !== remoteIP ? `${address} (${remoteIP})` : address || remoteIP;
}

/** Formats a percentage without decimals. */
export function formatPercent(percent: number): string {
  return `${Math.round(percent)}%`;
}

/** Formats a YYYY-MM-DD date. Read as UTC and shown as UTC, so that no time zone moves the day. */
export function formatDate(date: string, locale: string): string {
  return date ? new Date(`${date}T00:00:00Z`).toLocaleDateString(locale, { timeZone: 'UTC' }) : '—';
}

/** Returns the current day of the user as YYYY-MM-DD. */
export function localToday(): string {
  const now = new Date();
  const pad = (value: number) => String(value).padStart(2, '0');
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`;
}

/** Turns an amount into hundredths. Rounds, because 19.99 * 100 is not an integer in floating point. */
export function toCents(amount: number): number {
  return Math.round(amount * 100);
}
