import { timestampDate } from "@bufbuild/protobuf/wkt";
import { formatDistanceStrict } from "date-fns";
import { type Chat, ChatKind } from "@/gen/wabkp/v1/chat_pb";
import { formatJid } from "@/lib/account";

/** The text to show for a chat: its name, or the phone number, or a placeholder. */
export function chatTitle(chat: Pick<Chat, "name" | "jid" | "kind">): string {
  if (chat.name) return chat.name;
  switch (chat.kind) {
    case ChatKind.GROUP:
      return "Unnamed group";
    case ChatKind.COMMUNITY:
      return "Unnamed community";
    case ChatKind.NEWSLETTER:
      return "Unnamed channel";
    case ChatKind.BROADCAST:
      return "Broadcast list";
    default:
      return formatJid(chat.jid);
  }
}

/** One or two letters for the avatar. */
export function initials(title: string): string {
  const words = title
    .trim()
    .split(/\s+/)
    .filter((w) => /[\p{L}\p{N}]/u.test(w));
  if (words.length === 0) return "?";
  const letter = (w: string) => Array.from(w.replace(/^[^\p{L}\p{N}]+/u, ""))[0] ?? "";
  const first = letter(words[0]!);
  const second = words.length > 1 ? letter(words[words.length - 1]!) : "";
  return (first + second).toUpperCase();
}

export interface KindStyle {
  label: string;
  className: string;
}

const base = "border-transparent";

export function kindStyle(kind: ChatKind): KindStyle {
  switch (kind) {
    case ChatKind.DM:
      return { label: "Direct", className: `${base} bg-sky-500/15 text-sky-600 dark:text-sky-400` };
    case ChatKind.GROUP:
      return {
        label: "Group",
        className: `${base} bg-emerald-500/15 text-emerald-600 dark:text-emerald-400`,
      };
    case ChatKind.COMMUNITY:
      return {
        label: "Community",
        className: `${base} bg-violet-500/15 text-violet-600 dark:text-violet-400`,
      };
    case ChatKind.BROADCAST:
      return {
        label: "Broadcast",
        className: `${base} bg-amber-500/15 text-amber-600 dark:text-amber-400`,
      };
    case ChatKind.NEWSLETTER:
      return {
        label: "Channel",
        className: `${base} bg-rose-500/15 text-rose-600 dark:text-rose-400`,
      };
    default:
      return { label: "Unknown", className: `${base} bg-muted text-muted-foreground` };
  }
}

/** Kinds for the filter select. */
export const KIND_FILTERS: { value: string; label: string; kind?: ChatKind }[] = [
  { value: "all", label: "All kinds" },
  { value: "dm", label: "Direct", kind: ChatKind.DM },
  { value: "group", label: "Groups", kind: ChatKind.GROUP },
  { value: "community", label: "Communities", kind: ChatKind.COMMUNITY },
  { value: "broadcast", label: "Broadcasts", kind: ChatKind.BROADCAST },
  { value: "newsletter", label: "Channels", kind: ChatKind.NEWSLETTER },
];

/** "3 hours ago", or "No messages" if the chat has no known message. */
export function lastMessageText(chat: Pick<Chat, "lastMsgAt">, now: Date = new Date()): string {
  if (!chat.lastMsgAt) return "No messages";
  return formatDistanceStrict(timestampDate(chat.lastMsgAt), now, { addSuffix: true });
}

/** The history sync is running if the progress is below 100 %. */
export function isHistorySyncing(progress: number): boolean {
  return progress < 100;
}
