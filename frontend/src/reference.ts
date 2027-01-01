// References that identify a manually confirmed payment.
//
// A dialog chooses one when it opens. If an answer gets lost and the admin confirms again, the API
// recognizes the payment by its reference instead of booking it twice.

/** Returns a new unique reference. */
export function newReference(): string {
  // getRandomValues and not randomUUID, which browsers offer on HTTPS pages only.
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return `manual-${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`;
}
