// The subset of JSON Schema Draft 2020-12 needed to render driver settings:
// https://json-schema.org/draft/2020-12
// "not" and "additionalProperties" are not evaluated; the server's own
// validation stays authoritative.
import type { Translate } from '../i18n';

export interface JsonSchema {
  $ref?: string;
  $defs?: Record<string, JsonSchema>;
  title?: string;
  description?: string;
  type?: string;
  default?: unknown;
  const?: unknown;
  enum?: unknown[];
  writeOnly?: boolean;
  properties?: Record<string, JsonSchema>;
  required?: string[];
  items?: JsonSchema;
  minItems?: number;
  maxItems?: number;
  minLength?: number;
  maxLength?: number;
  pattern?: string;
  minimum?: number;
  maximum?: number;
  oneOf?: JsonSchema[];
  allOf?: JsonSchema[];
  if?: JsonSchema;
  then?: JsonSchema;
  else?: JsonSchema;
}

const MAX_REF_HOPS = 16;

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** Follows local references such as "#/$defs/name"; siblings of $ref win. */
export function deref(schema: JsonSchema, root: JsonSchema): JsonSchema {
  let current: JsonSchema = schema;
  for (let hop = 0; hop < MAX_REF_HOPS; hop++) {
    const { $ref: ref, ...siblings }: JsonSchema = current;
    if (ref === undefined) break;
    current = { ...lookup(ref, root), ...siblings };
  }
  return current;
}

function lookup(ref: string, root: JsonSchema): JsonSchema {
  if (!ref.startsWith('#')) return {};
  let node: unknown = root;
  for (const part of ref.slice(1).split('/').slice(1)) {
    const key = part.replace(/~1/g, '/').replace(/~0/g, '~');
    node = isRecord(node) ? node[key] : undefined;
  }
  return (node ?? {}) as JsonSchema;
}

/** The closed set of values a schema permits, if it has one. */
export function allowedValues(schema: JsonSchema): unknown[] | undefined {
  return schema.const !== undefined ? [schema.const] : schema.enum;
}

/** Evaluates the keywords used in "if" conditions. */
function matches(schema: JsonSchema, value: unknown): boolean {
  const allowed = allowedValues(schema);
  if (allowed && !allowed.includes(value)) return false;
  if (!isRecord(value)) return true;
  if ((schema.required ?? []).some((key) => value[key] == null)) return false;
  return Object.entries(schema.properties ?? {}).every(
    ([key, property]) => value[key] == null || matches(property, value[key]),
  );
}

/** Combines two schemas that must both hold. */
function merge(a: JsonSchema, b: JsonSchema, root: JsonSchema): JsonSchema {
  const left = deref(a, root);
  const right = deref(b, root);
  const result: JsonSchema = { ...left, ...right };

  const leftAllowed = allowedValues(left);
  const rightAllowed = allowedValues(right);
  if (leftAllowed && rightAllowed) {
    result.const = undefined;
    result.enum = leftAllowed.filter((value) => rightAllowed.includes(value));
  }
  if (left.required && right.required) {
    result.required = [...new Set([...left.required, ...right.required])];
  }
  if (left.properties && right.properties) {
    const properties = { ...left.properties };
    for (const [key, property] of Object.entries(right.properties)) {
      properties[key] = key in properties ? merge(properties[key], property, root) : property;
    }
    result.properties = properties;
  }
  return result;
}

/** Resolves references and the conditional rules that apply to the value. */
export function effectiveSchema(schema: JsonSchema, value: unknown, root: JsonSchema): JsonSchema {
  const base = deref(schema, root);
  let result = base;
  for (const entry of base.allOf ?? []) {
    const rule = deref(entry, root);
    const applied = rule.if ? (matches(rule.if, value ?? {}) ? rule.then : rule.else) : rule;
    if (applied) result = merge(result, applied, root);
  }
  return result;
}

/** Returns why a scalar value violates the schema, or undefined if it is valid. */
export function scalarError(
  schema: JsonSchema,
  value: unknown,
  root: JsonSchema,
  t: Translate,
): string | undefined {
  if (schema.oneOf) {
    const valid = schema.oneOf.some(
      (option) => scalarError(deref(option, root), value, root, t) === undefined,
    );
    return valid ? undefined : (schema.description ?? t('Invalid value'));
  }
  const allowed = allowedValues(schema);
  if (allowed && !allowed.includes(value)) {
    return t('Not allowed in combination with the other settings');
  }
  if (schema.type === 'integer' || schema.type === 'number') {
    if (typeof value !== 'number') return t('Must be a number');
    if (schema.type === 'integer' && !Number.isInteger(value)) return t('Must be a whole number');
    if (schema.minimum !== undefined && value < schema.minimum) {
      return t('Must be at least {min}', { min: schema.minimum });
    }
    if (schema.maximum !== undefined && value > schema.maximum) {
      return t('Must be at most {max}', { max: schema.maximum });
    }
  }
  if (schema.type === 'string') {
    if (typeof value !== 'string') return t('Must be text');
    const length = [...value].length;
    if (schema.minLength !== undefined && length < schema.minLength) {
      return t('Use at least {min} characters', { min: schema.minLength });
    }
    if (schema.maxLength !== undefined && length > schema.maxLength) {
      return t('Use at most {max} characters', { max: schema.maxLength });
    }
    if (schema.pattern !== undefined && !new RegExp(schema.pattern, 'u').test(value)) {
      return t('Must match {pattern}', { pattern: schema.pattern });
    }
  }
  return undefined;
}

/**
 * Initial values: only required properties are set to their default. For the
 * others, leaving them out already means the default.
 */
export function requiredDefaults(schema: JsonSchema, root: JsonSchema): Record<string, unknown> {
  const result: Record<string, unknown> = {};
  for (const key of schema.required ?? []) {
    const property = schema.properties?.[key];
    const value = property && deref(property, root).default;
    if (value !== undefined) result[key] = value;
  }
  return result;
}

/**
 * Drops unset values and the containers left empty by that, before submitting.
 * A form creates an object for every nested field, even an untouched one, and the
 * API takes the mere presence of some objects, such as "extra", as a setting.
 */
export function compactValue(value: unknown): unknown {
  if (value == null) return undefined;
  if (Array.isArray(value)) {
    const items = value.map(compactValue).filter((item) => item !== undefined);
    return items.length > 0 ? items : undefined;
  }
  if (isRecord(value)) {
    const entries = Object.entries(value)
      .map(([key, item]) => [key, compactValue(item)] as const)
      .filter(([, item]) => item !== undefined);
    return entries.length > 0 ? Object.fromEntries(entries) : undefined;
  }
  return value;
}

/** Drops unset values and masks write-only ones, for display. */
export function previewValue(schema: JsonSchema, value: unknown, root: JsonSchema): unknown {
  const resolved = deref(schema, root);
  if (value == null) return undefined;
  if (resolved.writeOnly) return '********';
  if (Array.isArray(value)) {
    const items = resolved.items ?? {};
    return value.length > 0
      ? value.map((item: unknown) => previewValue(items, item, root) ?? null)
      : undefined;
  }
  if (isRecord(value)) {
    const entries = Object.entries(value)
      .map(([key, item]) => [key, previewValue(resolved.properties?.[key] ?? {}, item, root)] as const)
      .filter(([, item]) => item !== undefined);
    return entries.length > 0 ? Object.fromEntries(entries) : undefined;
  }
  return value;
}
