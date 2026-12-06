import { describe, expect, test } from "vitest";
import { validatePhone } from "./phone";

describe("validatePhone", () => {
  test.each(["+49 151 1234 5678", "381641234567", "+1 (415) 555-0100"])("accepts %s", (v) => {
    expect(validatePhone(v)).toBeUndefined();
  });

  test.each([
    ["", /Enter/],
    ["abc", /Enter/],
    ["0151 1234567", /country code/],
    ["+12345", /short/],
    ["+1234567890123456", /long/],
  ])("rejects %j", (v, message) => {
    expect(validatePhone(v)).toMatch(message);
  });
});
