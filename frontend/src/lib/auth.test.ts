import { describe, expect, test } from "vitest";
import { loginPath, safeNext } from "./auth";

describe("safeNext", () => {
  test("keeps local paths with query and hash", () => {
    expect(safeNext("/settings")).toBe("/settings");
    expect(safeNext("/accounts/3/chats?q=a#top")).toBe("/accounts/3/chats?q=a#top");
  });

  test("rejects external and malformed targets", () => {
    expect(safeNext("https://evil.example")).toBe("/");
    expect(safeNext("//evil.example")).toBe("/");
    expect(safeNext("/\\evil.example")).toBe("/");
    expect(safeNext("javascript:alert(1)")).toBe("/");
    expect(safeNext("")).toBe("/");
    expect(safeNext(null)).toBe("/");
    expect(safeNext(undefined)).toBe("/");
  });

  test("does not loop back to the login page", () => {
    expect(safeNext("/login")).toBe("/");
    expect(safeNext("/login?next=%2Fjobs")).toBe("/");
  });
});

describe("loginPath", () => {
  test("encodes the return path", () => {
    expect(loginPath("/jobs?state=running")).toBe("/login?next=%2Fjobs%3Fstate%3Drunning");
  });

  test("omits next for the home page and unsafe paths", () => {
    expect(loginPath("/")).toBe("/login");
    expect(loginPath("//evil.example")).toBe("/login");
  });
});
