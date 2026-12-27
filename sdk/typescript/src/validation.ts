import type { ProjectAction } from './generated/types.gen';

// The checks in this file reject a request before it is sent. They follow the
// limits in the OpenAPI contract.

const MAX_NAME_CHARACTERS = 200;
const MAX_ROLE_CHARACTERS = 128;
const MAX_GRANTS = 32;
const MAX_PAGE_SIZE = 100;
const MAX_CURSOR_BYTES = 1024;
const MAX_IDEMPOTENCY_KEY_CHARACTERS = 255;
const MAX_INT64 = 2n ** 63n - 1n;

/** Every action that a project role or API key can be granted. */
export const PROJECT_ACTIONS = [
  'interaction:create',
  'embedding:create',
  'file:read',
  'file:write',
  'media:create',
  'realtime:create',
  'tool:invoke',
  'project:read',
  'project:admin',
] as const satisfies readonly ProjectAction[];

/**
 * Returns the idempotency key for a request, and creates one if the caller has
 * none. Every error of the request carries the key, so that the caller can send
 * the same request again.
 */
export function idempotencyKey(value: string | undefined): string {
  if (value === undefined) {
    // Unlike randomUUID, this also works on pages without HTTPS.
    const bytes = crypto.getRandomValues(new Uint8Array(16));
    return Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('');
  }
  const key = value.trim();
  if (!/^[\x20-\x7e]+$/.test(key) || key.length > MAX_IDEMPOTENCY_KEY_CHARACTERS) {
    throw new TypeError(
      `idempotencyKey must contain 1 to ${MAX_IDEMPOTENCY_KEY_CHARACTERS} printable ASCII characters`,
    );
  }
  return key;
}

/** Returns an ID as one segment of a URL path. */
export function pathSegment(id: string): string {
  const trimmed = id.trim();
  // URLs treat dots as a reference to another path, even when they are escaped.
  if (trimmed === '' || trimmed === '.' || trimmed === '..') {
    throw new TypeError('id must be the ID of a resource');
  }
  return encodeURIComponent(trimmed);
}

export function checkName(value: string, name: string): void {
  if (!hasCharacters(value.trim(), MAX_NAME_CHARACTERS)) {
    throw new TypeError(`${name} must contain 1 to ${MAX_NAME_CHARACTERS} characters`);
  }
}

export function checkGrants(grants: {
  roles?: readonly string[];
  actions?: readonly string[];
}): void {
  const actions: readonly string[] = PROJECT_ACTIONS;
  checkUniqueList(grants.actions, 'actions', (action) => actions.includes(action));
  checkUniqueList(
    grants.roles,
    'roles',
    (role) => role === role.trim() && hasCharacters(role, MAX_ROLE_CHARACTERS),
  );
}

function checkUniqueList(
  values: readonly string[] | undefined,
  name: string,
  isValid: (value: string) => boolean,
): void {
  if (values === undefined) return;
  if (values.length > MAX_GRANTS) throw new TypeError(`${name} must contain at most ${MAX_GRANTS} values`);
  if (!values.every(isValid)) throw new TypeError(`${name} contains an invalid value`);
  if (new Set(values).size !== values.length) throw new TypeError(`${name} must contain unique values`);
}

export function checkPage(page: { limit?: number | undefined; cursor?: string | undefined }): void {
  const { limit, cursor } = page;
  if (limit !== undefined && !(Number.isInteger(limit) && limit >= 1 && limit <= MAX_PAGE_SIZE)) {
    throw new TypeError(`limit must be an integer between 1 and ${MAX_PAGE_SIZE}`);
  }
  if (cursor === undefined) return;
  if (cursor.trim() === '') throw new TypeError('cursor must not be blank');
  if (new TextEncoder().encode(cursor).byteLength > MAX_CURSOR_BYTES) {
    throw new TypeError(`cursor must not exceed ${MAX_CURSOR_BYTES} bytes`);
  }
}

/** Checks an amount in nano-USD, which is a string because it can exceed 2^53. */
export function checkNanoUSD(value: string, name: string): void {
  if (!/^[1-9][0-9]*$/.test(value) || BigInt(value) > MAX_INT64) {
    throw new TypeError(`${name} must be a positive decimal integer that fits in 64 bits`);
  }
}

export function checkPositiveInteger(value: number, name: string): void {
  if (!Number.isSafeInteger(value) || value <= 0) {
    throw new TypeError(`${name} must be a positive safe integer`);
  }
}

function hasCharacters(value: string, maximum: number): boolean {
  const characters = [...value].length;
  return characters >= 1 && characters <= maximum;
}
