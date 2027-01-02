// Rules and random values for the secret base paths. They mirror internal/api/paths.go, so that the
// form can show mistakes and previews; the server checks everything again.

export const DEFAULT_SUB_PATH = '/sub';

const RANDOM_LENGTH = 12;
const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
const RESERVED = ['api', 'assets', 'health'];

function segmentOf(text: string): string {
  return text.trim().replace(/^\//, '').replace(/\/$/, '');
}

/** Whether the text is a single allowed segment, with or without slashes around it. */
export function isBasePath(text: string): boolean {
  const segment = segmentOf(text);
  return /^[A-Za-z0-9_-]{1,64}$/.test(segment) && !RESERVED.includes(segment.toLowerCase());
}

/** Returns "/segment", or an empty string for the root. */
export function normalizeBasePath(text: string): string {
  const segment = segmentOf(text);
  return segment === '' ? '' : `/${segment}`;
}

/** Returns a path of 12 random letters and digits, about 71 bits. */
export function randomBasePath(): string {
  // Bytes above the last multiple of the alphabet are dropped; a plain remainder would prefer
  // its first letters.
  const limit = 256 - (256 % ALPHABET.length);
  let path = '/';
  while (path.length <= RANDOM_LENGTH) {
    for (const byte of crypto.getRandomValues(new Uint8Array(RANDOM_LENGTH))) {
      if (byte < limit && path.length <= RANDOM_LENGTH) path += ALPHABET.charAt(byte % ALPHABET.length);
    }
  }
  return path;
}
