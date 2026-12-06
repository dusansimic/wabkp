import { AccountStatus } from "@/gen/wabkp/v1/account_pb";

/** Status detail that means "WhatsApp rejects this version of wabkp". */
export const CLIENT_OUTDATED = "client_outdated";

/** Shows the phone number of a JID like "4915112345678:7@s.whatsapp.net". */
export function formatJid(jid: string): string {
  const user = jid.split("@")[0]?.split(":")[0] ?? "";
  return /^\d+$/.test(user) ? `+${user}` : jid;
}

export interface StatusStyle {
  label: string;
  /** Classes for the badge (colors). */
  className: string;
}

const base = "border-transparent";

export function statusStyle(status: AccountStatus): StatusStyle {
  switch (status) {
    case AccountStatus.CONNECTED:
      return {
        label: "Connected",
        className: `${base} bg-emerald-500/15 text-emerald-600 dark:text-emerald-400`,
      };
    case AccountStatus.PAIRING:
      return {
        label: "Pairing",
        className: `${base} bg-sky-500/15 text-sky-600 dark:text-sky-400`,
      };
    case AccountStatus.DISCONNECTED:
      return {
        label: "Disconnected",
        className: `${base} bg-amber-500/15 text-amber-600 dark:text-amber-400`,
      };
    case AccountStatus.BANNED:
      return { label: "Banned", className: `${base} bg-destructive/15 text-destructive` };
    case AccountStatus.UNLINKED:
      return { label: "Unlinked", className: `${base} bg-muted text-muted-foreground` };
    default:
      return { label: "Unknown", className: `${base} bg-muted text-muted-foreground` };
  }
}

/** Reconnect makes sense for these states. */
export function canReconnect(status: AccountStatus): boolean {
  return status === AccountStatus.DISCONNECTED || status === AccountStatus.BANNED;
}

/** Unlink makes sense while the device is still linked. */
export function canUnlink(status: AccountStatus): boolean {
  return status !== AccountStatus.UNLINKED;
}
