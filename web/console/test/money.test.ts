import { describe, expect, it } from "vitest";
import { formatNanos, nanosToDecimal, nanosToUSD, usdToNanos } from "../src/api/money";

const MAX = "9223372036854775807";

describe("amounts in nano-USD", () => {
  it.each([
    ["25", "25000000000"],
    ["0.000000001", "1"],
    ["19.123456789", "19123456789"],
    [" 0250.50 ", "250500000000"],
    ["9223372036.854775807", MAX],
  ])("reads %j", (input, nanos) => {
    expect(usdToNanos(input)).toBe(nanos);
  });

  it.each([
    ["", "9 decimal places"],
    ["1.0000000001", "9 decimal places"],
    ["1e3", "9 decimal places"],
    ["-1", "9 decimal places"],
    ["1,000", "9 decimal places"],
    ["0", "greater than zero"],
    ["0.000000000", "greater than zero"],
    ["9223372036.854775808", "larger than the gateway can store"],
  ])("rejects %j", (input, message) => {
    expect(() => usdToNanos(input)).toThrow(message);
  });

  it.each([
    ["0", "0", "$0", "0"],
    ["1", "0.000000001", "$0.000000001", "1"],
    ["1250500000000", "1250.5", "$1,250.5", "1,250,500,000,000"],
    [MAX, "9223372036.854775807", "$9,223,372,036.854775807", "9,223,372,036,854,775,807"],
  ])("writes %s", (nanos, decimal, usd, formatted) => {
    expect(nanosToDecimal(nanos)).toBe(decimal);
    expect(nanosToUSD(nanos)).toBe(usd);
    expect(formatNanos(nanos)).toBe(formatted);
  });
});
