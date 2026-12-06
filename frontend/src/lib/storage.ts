/** Formats a byte count for people: "1.5 MB". Uses powers of 1024. */
export function formatBytes(bytes: bigint | number): string {
  const n = Number(bytes);
  if (!Number.isFinite(n) || n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  const i = Math.min(Math.floor(Math.log(n) / Math.log(1024)), units.length - 1);
  const value = n / 1024 ** i;
  return `${i === 0 || value >= 100 ? Math.round(value) : value.toFixed(1)} ${units[i]}`;
}

/** Formats a compression ratio: "3.4x". Zero means "no data". */
export function formatRatio(ratio: number): string {
  return ratio > 0 ? `${ratio.toFixed(ratio >= 10 ? 0 : 1)}x` : "-";
}

/** The share of the stored size in the raw size, 0 to 100 (for a progress bar). */
export function storedPercent(raw: bigint, stored: bigint): number {
  if (raw <= 0n) return 0;
  return Math.min(100, Math.round((Number(stored) / Number(raw)) * 100));
}

/** The states in the order that they show up in the UI, with a label. */
export const MEDIA_STATE_ORDER = [
  ["stored", "Stored"],
  ["pending", "Pending"],
  ["downloading", "Downloading"],
  ["retry_requested", "Retry requested"],
  ["failed", "Failed"],
  ["unavailable", "Unavailable"],
  ["skipped", "Skipped"],
] as const;
