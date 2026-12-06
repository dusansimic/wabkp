import { type MessageInitShape, create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { expect, test } from "vitest";
import { MediaState, MessageKind, MessageSchema } from "@/gen/wabkp/v1/message_pb";
import {
  buildRows,
  flattenPages,
  kindLabel,
  mediaStateStyle,
  quoteSender,
  quoteText,
  reactionLabel,
  reactionTitle,
  senderLabel,
} from "./messages";

function msg(id: string, date: string, extra: MessageInitShape<typeof MessageSchema> = {}) {
  return create(MessageSchema, { waId: id, ts: timestampFromDate(new Date(date)), ...extra });
}

test("flattenPages puts the oldest page first", () => {
  const newest = { messages: [msg("c", "2026-01-03T10:00:00"), msg("d", "2026-01-03T11:00:00")] };
  const older = { messages: [msg("a", "2026-01-02T10:00:00"), msg("b", "2026-01-02T11:00:00")] };
  expect(flattenPages([newest, older]).map((m) => m.waId)).toEqual(["a", "b", "c", "d"]);
});

test("buildRows marks the first message of a day", () => {
  const rows = buildRows(
    [
      msg("a", "2026-01-02T10:00:00"),
      msg("b", "2026-01-02T11:00:00"),
      msg("c", "2026-01-03T09:00:00"),
    ],
    false,
  );
  expect(rows.map((r) => r.dayStart !== undefined)).toEqual([true, false, true]);
});

test("buildRows shows the sender name in groups when the sender changes", () => {
  const rows = buildRows(
    [
      msg("a", "2026-01-02T10:00:00", { senderJid: "1@s" }),
      msg("b", "2026-01-02T10:01:00", { senderJid: "1@s" }),
      msg("c", "2026-01-02T10:02:00", { senderJid: "2@s" }),
      msg("d", "2026-01-02T10:03:00", { fromMe: true }),
      msg("e", "2026-01-03T10:03:00", { senderJid: "2@s" }),
    ],
    true,
  );
  expect(rows.map((r) => r.showSender)).toEqual([true, false, true, false, true]);
  expect(
    buildRows([msg("a", "2026-01-02T10:00:00", { senderJid: "1@s" })], false)[0]!.showSender,
  ).toBe(false);
});

test("senderLabel prefers the name, then the phone number", () => {
  expect(senderLabel({ senderName: "Ana", senderJid: "4915112345678@s.whatsapp.net" })).toBe("Ana");
  expect(senderLabel({ senderName: "", senderJid: "4915112345678@s.whatsapp.net" })).toBe(
    "+4915112345678",
  );
  expect(senderLabel({ senderName: "", senderJid: "" })).toBe("Unknown");
});

test("labels", () => {
  expect(kindLabel(MessageKind.VOICE)).toBe("Voice message");
  expect(kindLabel(MessageKind.UNSPECIFIED)).toBe("Message");
  expect(mediaStateStyle(MediaState.STORED).label).toBe("Stored");
  expect(mediaStateStyle(MediaState.UNAVAILABLE).label).toBe("Unavailable");
});

test("reaction chips show a count only for many people", () => {
  expect(reactionLabel({ emoji: "👍", senders: ["Ann"] })).toBe("👍");
  expect(reactionLabel({ emoji: "👍", senders: ["Ann", "Bob"] })).toBe("👍 2");
  expect(reactionTitle({ senders: ["Ann", "Bob"] })).toBe("Ann, Bob");
});

test("quote preview falls back to the kind", () => {
  expect(quoteText({ text: "lunch?", kind: MessageKind.TEXT })).toBe("lunch?");
  expect(quoteText({ text: "", kind: MessageKind.IMAGE })).toBe("Photo");
  expect(quoteSender({ senderName: "" })).toBe("Unknown");
  expect(quoteSender({ senderName: "Ann" })).toBe("Ann");
});
