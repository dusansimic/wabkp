import { expect, test } from "vitest";
import { formatBytes, formatRatio, storedPercent } from "./storage";

test("formatBytes", () => {
  expect(formatBytes(0n)).toBe("0 B");
  expect(formatBytes(512n)).toBe("512 B");
  expect(formatBytes(1536n)).toBe("1.5 KB");
  expect(formatBytes(5n * 1024n * 1024n)).toBe("5.0 MB");
  expect(formatBytes(250 * 1024 * 1024)).toBe("250 MB");
  expect(formatBytes(3n * 1024n ** 4n)).toBe("3.0 TB");
});

test("formatRatio", () => {
  expect(formatRatio(0)).toBe("-");
  expect(formatRatio(3.456)).toBe("3.5x");
  expect(formatRatio(12.4)).toBe("12x");
});

test("storedPercent", () => {
  expect(storedPercent(0n, 0n)).toBe(0);
  expect(storedPercent(1000n, 250n)).toBe(25);
  expect(storedPercent(100n, 400n)).toBe(100);
});
