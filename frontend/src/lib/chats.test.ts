import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "vitest";
import { ChatKind } from "@/gen/wabkp/v1/chat_pb";
import { chatTitle, initials, isHistorySyncing, kindStyle, lastMessageText } from "./chats";

describe("chatTitle", () => {
  test("uses the name", () => {
    expect(chatTitle({ name: "Mira", jid: "1@s.whatsapp.net", kind: ChatKind.DM })).toBe("Mira");
  });
  test("falls back to the phone number for direct chats", () => {
    expect(chatTitle({ name: "", jid: "4915112345678@s.whatsapp.net", kind: ChatKind.DM })).toBe(
      "+4915112345678",
    );
  });
  test("has placeholders for the other kinds", () => {
    expect(chatTitle({ name: "", jid: "1-2@g.us", kind: ChatKind.GROUP })).toBe("Unnamed group");
    expect(chatTitle({ name: "", jid: "1-2@g.us", kind: ChatKind.COMMUNITY })).toBe(
      "Unnamed community",
    );
  });
});

describe("initials", () => {
  test("one or two letters", () => {
    expect(initials("Mira")).toBe("M");
    expect(initials("mira petrovic")).toBe("MP");
    expect(initials("Ana Maria Jovanovic")).toBe("AJ");
  });
  test("skips symbols and handles empty text", () => {
    expect(initials("  ")).toBe("?");
    expect(initials("🔥 Team")).toBe("T");
    expect(initials("+49 151")).toBe("41");
    expect(initials("Đorđe Šaš")).toBe("ĐŠ");
  });
});

describe("kindStyle", () => {
  test("every kind has a label", () => {
    for (const k of [
      ChatKind.DM,
      ChatKind.GROUP,
      ChatKind.COMMUNITY,
      ChatKind.BROADCAST,
      ChatKind.NEWSLETTER,
    ]) {
      expect(kindStyle(k).label).not.toBe("Unknown");
    }
    expect(kindStyle(ChatKind.UNSPECIFIED).label).toBe("Unknown");
  });
});

describe("lastMessageText", () => {
  const now = new Date("2026-12-06T12:00:00Z");
  test("relative time", () => {
    const lastMsgAt = timestampFromDate(new Date("2026-12-06T09:00:00Z"));
    expect(lastMessageText({ lastMsgAt }, now)).toBe("3 hours ago");
  });
  test("no message", () => {
    expect(lastMessageText({ lastMsgAt: undefined }, now)).toBe("No messages");
  });
});

describe("isHistorySyncing", () => {
  test("below 100", () => {
    expect(isHistorySyncing(0)).toBe(true);
    expect(isHistorySyncing(99)).toBe(true);
    expect(isHistorySyncing(100)).toBe(false);
  });
});
