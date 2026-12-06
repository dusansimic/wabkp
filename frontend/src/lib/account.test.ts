import { describe, expect, test } from "vitest";
import { AccountStatus } from "@/gen/wabkp/v1/account_pb";
import { canReconnect, canUnlink, formatJid, statusStyle } from "./account";

describe("formatJid", () => {
  test("shows the phone number", () => {
    expect(formatJid("4915112345678:7@s.whatsapp.net")).toBe("+4915112345678");
    expect(formatJid("4915112345678@s.whatsapp.net")).toBe("+4915112345678");
  });
  test("keeps other values", () => {
    expect(formatJid("abc@lid")).toBe("abc@lid");
    expect(formatJid("")).toBe("");
  });
});

describe("status helpers", () => {
  test("every known status has a label", () => {
    for (const s of [
      AccountStatus.PAIRING,
      AccountStatus.CONNECTED,
      AccountStatus.DISCONNECTED,
      AccountStatus.UNLINKED,
      AccountStatus.BANNED,
    ]) {
      expect(statusStyle(s).label).not.toBe("Unknown");
    }
    expect(statusStyle(AccountStatus.UNSPECIFIED).label).toBe("Unknown");
  });

  test("actions by status", () => {
    expect(canReconnect(AccountStatus.DISCONNECTED)).toBe(true);
    expect(canReconnect(AccountStatus.CONNECTED)).toBe(false);
    expect(canReconnect(AccountStatus.UNLINKED)).toBe(false);
    expect(canUnlink(AccountStatus.CONNECTED)).toBe(true);
    expect(canUnlink(AccountStatus.UNLINKED)).toBe(false);
  });
});
