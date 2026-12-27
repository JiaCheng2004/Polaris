// The gateway sends amounts as decimal strings in nano-USD. They can exceed the
// integers that a JavaScript number holds exactly, so these functions use BigInt.

const NANOS_PER_USD = 1_000_000_000n;
const MAX_NANOS = 2n ** 63n - 1n;

/** Converts an entered amount in USD to nano-USD without rounding. */
export function usdToNanos(input: string): string {
  const match = /^(\d+)(?:\.(\d{1,9}))?$/.exec(input.trim());
  if (!match) throw new Error("Enter an amount in USD with at most 9 decimal places, such as 250.50.");
  const [, whole = "", fraction = ""] = match;
  const nanos = BigInt(whole) * NANOS_PER_USD + BigInt(fraction.padEnd(9, "0"));
  if (nanos === 0n) throw new Error("The limit must be greater than zero.");
  if (nanos > MAX_NANOS) throw new Error("This amount is larger than the gateway can store.");
  return nanos.toString();
}

/** Returns an amount as it is entered, such as "1250.5". */
export function nanosToDecimal(nanos: string): string {
  const value = BigInt(nanos);
  const fraction = (value % NANOS_PER_USD).toString().padStart(9, "0").replace(/0+$/, "");
  const whole = (value / NANOS_PER_USD).toString();
  return fraction === "" ? whole : `${whole}.${fraction}`;
}

/** Returns an amount for display, such as "$1,250.5". */
export function nanosToUSD(nanos: string): string {
  const [whole = "", fraction] = nanosToDecimal(nanos).split(".");
  const grouped = formatNanos(whole);
  return fraction === undefined ? `$${grouped}` : `$${grouped}.${fraction}`;
}

export function formatNanos(nanos: string): string {
  return BigInt(nanos).toLocaleString("en-US");
}
