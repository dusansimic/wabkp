import { timestampDate } from "@bufbuild/protobuf/wkt";
import { type Account, AccountStatus } from "@/gen/wabkp/v1/account_pb";
import { CLIENT_OUTDATED, formatJid } from "@/lib/account";

export type BannerKind = "client_outdated" | "banned" | "unlinked";

export interface AccountBanner {
  /** Stable key for React. */
  key: string;
  kind: BannerKind;
  title: string;
  message: string;
}

function accountName(a: Account): string {
  return a.pushName || formatJid(a.jid) || `Account ${a.id}`;
}

/**
 * Banners for accounts that need attention: WhatsApp rejects this version
 * (client outdated), the account is banned, or the phone unlinked the device.
 */
export function accountBanners(accounts: readonly Account[]): AccountBanner[] {
  const out: AccountBanner[] = [];
  for (const a of accounts) {
    const name = accountName(a);
    if (a.statusDetail === CLIENT_OUTDATED) {
      out.push({
        key: `outdated-${a.id}`,
        kind: "client_outdated",
        title: "Update wabkp",
        message: `WhatsApp rejects this version of wabkp (${name}). Update to the latest version, then reconnect.`,
      });
    } else if (a.status === AccountStatus.BANNED) {
      const until = a.bannedUntil ? ` until ${timestampDate(a.bannedUntil).toLocaleString()}` : "";
      out.push({
        key: `banned-${a.id}`,
        kind: "banned",
        title: "Account banned",
        message: `WhatsApp banned ${name}${until}. Backups of this account are paused.`,
      });
    } else if (a.status === AccountStatus.UNLINKED) {
      out.push({
        key: `unlinked-${a.id}`,
        kind: "unlinked",
        title: "Account unlinked",
        message: `${name} is no longer linked to a phone. Link it again to continue the backups.`,
      });
    }
  }
  return out;
}
