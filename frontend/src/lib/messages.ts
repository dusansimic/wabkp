import { timestampDate } from "@bufbuild/protobuf/wkt";
import { isSameDay } from "date-fns";
import {
  type ListMessagesResponse,
  type Message,
  type MessageReaction,
  type MessageReply,
  MediaState,
  MessageKind,
} from "@/gen/wabkp/v1/message_pb";
import { formatJid } from "@/lib/account";

/** A short name of a message kind. */
export function kindLabel(kind: MessageKind): string {
  switch (kind) {
    case MessageKind.TEXT:
      return "Text";
    case MessageKind.IMAGE:
      return "Photo";
    case MessageKind.VIDEO:
      return "Video";
    case MessageKind.PTV:
      return "Video note";
    case MessageKind.VOICE:
      return "Voice message";
    case MessageKind.AUDIO:
      return "Audio";
    case MessageKind.DOCUMENT:
      return "Document";
    case MessageKind.STICKER:
      return "Sticker";
    case MessageKind.LOCATION:
      return "Location";
    case MessageKind.CONTACT:
      return "Contact";
    case MessageKind.POLL:
      return "Poll";
    case MessageKind.REACTION:
      return "Reaction";
    case MessageKind.EDIT:
      return "Edit";
    case MessageKind.REVOKE:
      return "Deleted message";
    case MessageKind.SYSTEM:
      return "System message";
    case MessageKind.UNAVAILABLE:
      return "Message not available";
    default:
      return "Message";
  }
}

/** True if the message carries a media file (it shows a media placeholder). */
export function hasMedia(m: Pick<Message, "media">): boolean {
  return m.media !== undefined;
}

export interface StateStyle {
  label: string;
  className: string;
}

const base = "border-transparent";

/** Label and colors of the state badge of a media file. */
export function mediaStateStyle(state: MediaState): StateStyle {
  switch (state) {
    case MediaState.STORED:
      return {
        label: "Stored",
        className: `${base} bg-emerald-500/15 text-emerald-600 dark:text-emerald-400`,
      };
    case MediaState.PENDING:
      return { label: "Pending", className: `${base} bg-muted text-muted-foreground` };
    case MediaState.DOWNLOADING:
      return {
        label: "Downloading",
        className: `${base} bg-sky-500/15 text-sky-600 dark:text-sky-400`,
      };
    case MediaState.RETRY_REQUESTED:
      return {
        label: "Retry requested",
        className: `${base} bg-amber-500/15 text-amber-600 dark:text-amber-400`,
      };
    case MediaState.UNAVAILABLE:
      return { label: "Unavailable", className: `${base} bg-destructive/15 text-destructive` };
    case MediaState.SKIPPED:
      return { label: "Skipped", className: `${base} bg-muted text-muted-foreground` };
    case MediaState.FAILED:
      return { label: "Failed", className: `${base} bg-destructive/15 text-destructive` };
    default:
      return { label: "Unknown", className: `${base} bg-muted text-muted-foreground` };
  }
}

/**
 * Joins the pages of the viewer into one list, oldest first. The first page
 * of the query is the newest. Inside a page the messages are oldest first.
 */
export function flattenPages(pages: Pick<ListMessagesResponse, "messages">[]): Message[] {
  return [...pages].reverse().flatMap((p) => p.messages);
}

/** The name above a bubble in a group chat. Falls back to the phone number. */
export function senderLabel(m: Pick<Message, "senderName" | "senderJid">): string {
  return m.senderName || formatJid(m.senderJid) || "Unknown";
}

/** A stable color class for a sender (a few readable colors). */
const SENDER_COLORS = [
  "text-sky-600 dark:text-sky-400",
  "text-emerald-600 dark:text-emerald-400",
  "text-violet-600 dark:text-violet-400",
  "text-amber-600 dark:text-amber-400",
  "text-rose-600 dark:text-rose-400",
  "text-teal-600 dark:text-teal-400",
];

export function senderColor(jid: string): string {
  let h = 0;
  for (const ch of jid) h = (h * 31 + ch.codePointAt(0)!) | 0;
  return SENDER_COLORS[Math.abs(h) % SENDER_COLORS.length]!;
}

/** A message with a flag that tells if a day heading goes above it. */
export interface Row {
  message: Message;
  /** The date of the message. Set if this is the first message of a day. */
  dayStart?: Date;
  /** True if the sender name is shown (group chat, other sender than the message above). */
  showSender: boolean;
}

/** Marks the first message of each day, and where a sender name is needed. */
export function buildRows(messages: Message[], isGroup: boolean): Row[] {
  const rows: Row[] = [];
  let prev: Message | undefined;
  for (const message of messages) {
    const date = message.ts ? timestampDate(message.ts) : undefined;
    const prevDate = prev?.ts ? timestampDate(prev.ts) : undefined;
    const newDay = date !== undefined && (prevDate === undefined || !isSameDay(date, prevDate));
    const sameSender =
      prev !== undefined &&
      !newDay &&
      prev.fromMe === message.fromMe &&
      prev.senderJid === message.senderJid;
    rows.push({
      message,
      dayStart: newDay ? date : undefined,
      showSender: isGroup && !message.fromMe && !sameSender,
    });
    prev = message;
  }
  return rows;
}

/** The text of a reaction chip: the emoji and the count if more than one person used it. */
export function reactionLabel(r: Pick<MessageReaction, "emoji" | "senders">): string {
  return r.senders.length > 1 ? `${r.emoji} ${r.senders.length}` : r.emoji;
}

/** The hover text of a reaction chip: who reacted. */
export function reactionTitle(r: Pick<MessageReaction, "senders">): string {
  return r.senders.join(", ");
}

/** The preview line of a quoted message: its text, or the name of its kind. */
export function quoteText(r: Pick<MessageReply, "text" | "kind">): string {
  return r.text || kindLabel(r.kind);
}

/** The name above a quote. */
export function quoteSender(r: Pick<MessageReply, "senderName">): string {
  return r.senderName || "Unknown";
}
