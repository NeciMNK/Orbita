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

/** Formats an amount in hundredths of a currency, for example "12.50 EUR". */
export function formatMoney(cents: number, currency: string): string {
  return `${(cents / 100).toFixed(2)} ${currency}`;
}

/** Formats a percentage without decimals. */
export function formatPercent(percent: number): string {
  return `${Math.round(percent)}%`;
}
