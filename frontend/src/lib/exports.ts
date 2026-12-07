import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { ContentKind } from "@/gen/wabkp/v1/backup_pb";
import {
  type CreateExportRequest,
  CreateExportRequestSchema,
  type Export,
  ExportFormat,
  ExportState,
} from "@/gen/wabkp/v1/export_pb";
import { CONTENT_OPTIONS, normalizeKinds, validateRange } from "@/lib/jobs";

/** The content kinds that an export can filter. Profile pictures are not messages. */
export const EXPORT_CONTENT_OPTIONS = CONTENT_OPTIONS.filter(
  (o) => o.kind !== ContentKind.PROFILE_PICTURES,
).map((o) => ({
  ...o,
  // An export has everything by default, stickers too.
  defaultOn: true,
}));

export const EXPORT_FORMATS: { value: ExportFormat; label: string; hint: string }[] = [
  { value: ExportFormat.HTML, label: "HTML", hint: "Pages you open in a browser, offline" },
  { value: ExportFormat.JSON, label: "JSON", hint: "For programs" },
  { value: ExportFormat.TXT, label: "TXT", hint: "Like the WhatsApp text export" },
];

export interface ExportFormValues {
  chatIds: bigint[];
  formats: ExportFormat[];
  kinds: ContentKind[];
  from: Date | undefined;
  to: Date | undefined;
}

export function defaultExportValues(chatIds: bigint[] = []): ExportFormValues {
  return {
    chatIds,
    formats: [ExportFormat.HTML],
    kinds: EXPORT_CONTENT_OPTIONS.map((o) => o.kind),
    from: undefined,
    to: undefined,
  };
}

/** Toggles a value in a list and keeps the list in the order of `order`. */
export function toggleIn<T>(list: readonly T[], value: T, on: boolean, order: readonly T[]): T[] {
  const set = new Set(list);
  if (on) set.add(value);
  else set.delete(value);
  return order.filter((v) => set.has(v));
}

/** An error text if the form cannot be sent, else undefined. */
export function validateExport(v: ExportFormValues): string | undefined {
  if (v.chatIds.length === 0) return "Select at least one chat";
  if (v.formats.length === 0) return "Select at least one format";
  return validateRange(v.from, v.to);
}

function startOfDay(d: Date): Date {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
}
function endOfDay(d: Date): Date {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate(), 23, 59, 59, 999);
}

export function toExportRequest(v: ExportFormValues): CreateExportRequest {
  return create(CreateExportRequestSchema, {
    chatIds: v.chatIds,
    formats: v.formats,
    kinds: normalizeKinds(v.kinds),
    from: v.from ? timestampFromDate(startOfDay(v.from)) : undefined,
    to: v.to ? timestampFromDate(endOfDay(v.to)) : undefined,
    timeZone: browserTimeZone(),
  });
}

/** IANA name of the time zone of the browser. The export shows times in it. */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

export function formatLabel(f: ExportFormat): string {
  return EXPORT_FORMATS.find((x) => x.value === f)?.label ?? "?";
}

export interface ExportStateStyle {
  label: string;
  className: string;
}

const base = "border-transparent";

export function exportStateStyle(state: ExportState): ExportStateStyle {
  switch (state) {
    case ExportState.QUEUED:
      return { label: "Queued", className: `${base} bg-muted text-muted-foreground` };
    case ExportState.RUNNING:
      return {
        label: "Running",
        className: `${base} bg-sky-500/15 text-sky-600 dark:text-sky-400`,
      };
    case ExportState.DONE:
      return {
        label: "Done",
        className: `${base} bg-emerald-500/15 text-emerald-600 dark:text-emerald-400`,
      };
    case ExportState.FAILED:
      return { label: "Failed", className: `${base} bg-destructive/15 text-destructive` };
    default:
      return { label: "Unknown", className: `${base} bg-muted text-muted-foreground` };
  }
}

/** True while the server still works on the export. */
export function isExportBusy(state: ExportState): boolean {
  return state === ExportState.QUEUED || state === ExportState.RUNNING;
}

/** True if at least one export of the list is busy (the list polls then). */
export function anyBusy(exports: readonly Pick<Export, "state">[] | undefined): boolean {
  return exports?.some((e) => isExportBusy(e.state)) ?? false;
}

/** Share of the finished chats, 0 to 100. A finished export is 100. */
export function exportPercent(e: Pick<Export, "state" | "chats" | "chatsDone">): number {
  if (e.state === ExportState.DONE) return 100;
  if (e.chats.length === 0) return 0;
  return Math.min(100, Math.round((e.chatsDone / e.chats.length) * 100));
}

/** The chat names of an export for a table cell: first two and a count. */
export function chatsSummary(chats: readonly { name: string }[]): string {
  const names = chats.map((c) => c.name || "Unnamed chat");
  if (names.length <= 2) return names.join(", ");
  return `${names.slice(0, 2).join(", ")} +${names.length - 2}`;
}

/** The download link of a finished export. */
export function exportDownloadUrl(e: Pick<Export, "id" | "downloadPath">): string {
  return e.downloadPath || `/files/exports/${e.id}`;
}
