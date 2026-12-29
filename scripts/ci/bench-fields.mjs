// Shared checks for the JSON emitted by the two benchmark writers.
import { readFileSync } from 'node:fs';

export const source = path =>
  readFileSync(new URL('../../sidecar/' + path, import.meta.url), 'utf8');
export const text = value => typeof value === 'string' && value.trim().length > 0;
export const count = n => Number.isSafeInteger(n) && n >= 0;
export const timestamp = v =>
  text(v) && /^\d{4}-\d\d-\d\dT/.test(v) && Number.isFinite(Date.parse(v));

export function check(ok, label) {
  if (!ok) throw Error('Invalid or incomplete ' + label);
}

// The expected inventory comes from this checkout, never from the observed row count.
export function exact(items, expected, label, key = item => item) {
  const missing = new Set(expected);
  check(Array.isArray(items) && items.length === missing.size, label);
  for (const item of items) check(item != null && missing.delete(key(item)), label);
}
