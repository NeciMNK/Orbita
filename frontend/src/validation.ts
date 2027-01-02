// Form rules that mirror the checks of internal/api, so that mistakes show up next
// to the field. They are a convenience only: the server validates everything again.
import type { FormRule } from 'antd';
import type { Translate } from './i18n';

export const MAX_NAME_LENGTH = 64;
const MAX_URL_LENGTH = 2048;

const FQDN_PATTERN =
  /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/i;
const IPV4_PATTERN = /^((25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(?!$)|$)){4}$/;

/** Whether the text is an RFC 1123 host name of at least two labels. */
export function isFQDN(text: string): boolean {
  // The pattern alone would accept 192.0.2.1; a numeric last label gives IPs away.
  return text.length <= 253 && FQDN_PATTERN.test(text) && !/\.\d+$/.test(text);
}

export function isIPv4(text: string): boolean {
  return IPV4_PATTERN.test(text);
}

/** Whether the text is an IP address. IPv6 may be in brackets, which the API removes. */
export function isIPAddress(text: string): boolean {
  if (isIPv4(text)) return true;
  const address = text.replace(/^\[(.*)\]$/, '$1');
  // The URL parser of the browser knows the IPv6 grammar. The character check keeps
  // anything else, such as another bracket, away from it.
  return /^[0-9a-f:.]+$/i.test(address) && URL.canParse(`http://[${address}]/`);
}

/** Whether the text is a domain or a single-label suffix, with or without leading dot. */
export function isDomainSuffix(text: string): boolean {
  const suffix = text.replace(/^\./, '');
  return isFQDN(suffix) || /^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/i.test(suffix);
}

/** Whether the text is an https:// URL without credentials, as the API accepts it for links. */
export function isHttpsLink(text: string): boolean {
  // Users open these links, so "javascript:" and the like must never pass. Only
  // printable ASCII is allowed because the value is also sent as a response header.
  if (text.length > MAX_URL_LENGTH || !/^https:\/\/[!-~]+$/i.test(text) || !URL.canParse(text)) {
    return false;
  }
  const url = new URL(text);
  return url.username === '' && url.password === '';
}

/** Builds a rule from a predicate. Empty values pass; combine it with "required". */
export function textRule(isValid: (text: string) => boolean, message: string): FormRule {
  return {
    validator: async (_rule: unknown, value: unknown) => {
      if (typeof value === 'string' && value !== '' && !isValid(value)) {
        throw new Error(message);
      }
    },
  };
}

/** Rules for the display name of any resource. */
export function nameRules(t: Translate, label: string): FormRule[] {
  return [
    { required: true, message: t('Required: {label}', { label }) },
    { max: MAX_NAME_LENGTH, message: t('Use at most {max} characters', { max: MAX_NAME_LENGTH }) },
    textRule((text) => text === text.trim(), t('Remove the surrounding spaces')),
  ];
}

/** Refuses "<" and ">", which the API does not accept in the names that users or nodes get to see. */
export function noMarkupRule(t: Translate): FormRule {
  return textRule((text) => !/[<>]/.test(text), t('Do not use < or >'));
}

/** Rules for the names of hosts, nodes, users, groups and everything else that the API checks for markup. */
export function plainNameRules(t: Translate, label: string): FormRule[] {
  return [...nameRules(t, label), noMarkupRule(t)];
}

export function httpsLinkRule(t: Translate): FormRule {
  return textRule(isHttpsLink, t('Enter an https:// URL without credentials, or leave this empty'));
}

/** Accepts an empty value or a three-letter upper-case currency code. */
export function currencyCodeRule(t: Translate): FormRule {
  return textRule((text) => /^[A-Z]{3}$/.test(text), t('Use a three-letter code such as EUR'));
}

/** Rules for a mandatory currency. */
export function currencyRules(t: Translate): FormRule[] {
  return [{ required: true, message: t('Currency is required') }, currencyCodeRule(t)];
}

/** Upper-cases while typing, as the API accepts only that form. */
export function upperCase(value: unknown): unknown {
  return typeof value === 'string' ? value.toUpperCase() : value;
}

/** Rules for a code from an authenticator app. */
export function totpCodeRules(t: Translate): FormRule[] {
  return [{ required: true, pattern: /^\d{6}$/, message: t('The code has 6 digits') }];
}
