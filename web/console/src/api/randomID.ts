/** Returns a random ID. Unlike crypto.randomUUID, this also works without HTTPS. */
export function randomID(): string {
  return crypto.getRandomValues(new Uint32Array(4)).join("-");
}
