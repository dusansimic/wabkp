import { create } from "@bufbuild/protobuf";
import { timestampDate, timestampFromDate } from "@bufbuild/protobuf/wkt";
import {
  type Job,
  type JobConfig,
  JobConfigSchema,
  JobMode,
  type JobProgress,
  JobState,
  type MediaCounts,
  ContentKind,
} from "@/gen/wabkp/v1/backup_pb";

/** One line of the content checklist (plan section 5.4). */
export interface ContentOption {
  kind: ContentKind;
  label: string;
  hint?: string;
  defaultOn: boolean;
  /** Text is always saved. The box is checked and cannot be changed. */
  locked?: boolean;
}

export const CONTENT_OPTIONS: ContentOption[] = [
  {
    kind: ContentKind.TEXT,
    label: "Messages",
    hint: "Text, captions, locations, contacts, polls, reactions",
    defaultOn: true,
    locked: true,
  },
  { kind: ContentKind.PHOTOS, label: "Photos", defaultOn: true },
  { kind: ContentKind.VIDEOS, label: "Videos (including GIFs)", defaultOn: true },
  { kind: ContentKind.VIDEO_NOTES, label: "Video notes", defaultOn: true },
  { kind: ContentKind.VOICE_NOTES, label: "Voice notes", defaultOn: true },
  { kind: ContentKind.AUDIO_FILES, label: "Audio files", defaultOn: true },
  { kind: ContentKind.DOCUMENTS, label: "Documents", defaultOn: true },
  { kind: ContentKind.STICKERS, label: "Stickers", defaultOn: false },
  {
    kind: ContentKind.PROFILE_PICTURES,
    label: "Profile pictures",
    hint: "Of the chat and, in a group, of its members. One request at a time, slowly.",
    defaultOn: false,
  },
];

export type ModeValue = "continuous" | "snapshot";

export interface BackupFormValues {
  mode: ModeValue;
  kinds: ContentKind[];
  from: Date | undefined;
  to: Date | undefined;
  fetchOlder: boolean;
}

export function defaultFormValues(): BackupFormValues {
  return {
    mode: "continuous",
    kinds: CONTENT_OPTIONS.filter((o) => o.defaultOn).map((o) => o.kind),
    from: undefined,
    to: undefined,
    fetchOlder: false,
  };
}

/** Returns the kinds with the text kind added, in checklist order. */
export function normalizeKinds(kinds: readonly ContentKind[]): ContentKind[] {
  const set = new Set(kinds);
  set.add(ContentKind.TEXT);
  return CONTENT_OPTIONS.map((o) => o.kind).filter((k) => set.has(k));
}

/** Turns or off one kind. The text kind cannot be turned off. */
export function toggleKind(kinds: readonly ContentKind[], kind: ContentKind, on: boolean) {
  if (kind === ContentKind.TEXT) return normalizeKinds(kinds);
  return normalizeKinds(on ? [...kinds, kind] : kinds.filter((k) => k !== kind));
}

/** An error text if the date range is wrong. */
export function validateRange(from: Date | undefined, to: Date | undefined): string | undefined {
  if (from && to && to.getTime() < from.getTime()) return "The end date is before the start date";
  return undefined;
}

/** The first moment of the start day and the last moment of the end day. */
function startOfDay(d: Date): Date {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
}
function endOfDay(d: Date): Date {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate(), 23, 59, 59, 999);
}

export function toJobConfig(v: BackupFormValues): JobConfig {
  return create(JobConfigSchema, {
    mode: v.mode === "snapshot" ? JobMode.SNAPSHOT : JobMode.CONTINUOUS,
    kinds: normalizeKinds(v.kinds),
    from: v.from ? timestampFromDate(startOfDay(v.from)) : undefined,
    to: v.to ? timestampFromDate(endOfDay(v.to)) : undefined,
    fetchOlder: v.fetchOlder,
  });
}

export function fromJobConfig(c: JobConfig | undefined): BackupFormValues {
  if (!c) return defaultFormValues();
  return {
    mode: c.mode === JobMode.SNAPSHOT ? "snapshot" : "continuous",
    kinds: normalizeKinds(c.kinds),
    from: c.from ? timestampDate(c.from) : undefined,
    to: c.to ? timestampDate(c.to) : undefined,
    fetchOlder: c.fetchOlder,
  };
}

export interface StateStyle {
  label: string;
  className: string;
}

const base = "border-transparent";
const grey = `${base} bg-muted text-muted-foreground`;
const blue = `${base} bg-sky-500/15 text-sky-600 dark:text-sky-400`;
const green = `${base} bg-emerald-500/15 text-emerald-600 dark:text-emerald-400`;
const amber = `${base} bg-amber-500/15 text-amber-600 dark:text-amber-400`;
const red = `${base} bg-destructive/15 text-destructive`;

/** Label and colors of the state badge. A paused job shows "Paused". */
export function jobStateStyle(state: JobState, paused = false): StateStyle {
  if (paused) return { label: "Paused", className: amber };
  switch (state) {
    case JobState.CREATED:
      return { label: "Created", className: grey };
    case JobState.IMPORTING:
      return { label: "Importing", className: blue };
    case JobState.DEEP_HISTORY:
      return { label: "Older history", className: blue };
    case JobState.MEDIA:
      return { label: "Media", className: blue };
    case JobState.LIVE:
      return { label: "Live", className: green };
    case JobState.DONE:
      return { label: "Done", className: green };
    case JobState.FAILED:
      return { label: "Failed", className: red };
    default:
      return { label: "Unknown", className: grey };
  }
}

/** The mode as a word. */
export function modeLabel(mode: JobMode | undefined): string {
  return mode === JobMode.SNAPSHOT ? "Snapshot" : "Continuous";
}

/** A job that still works (not live, done or failed). */
export function isJobBusy(state: JobState): boolean {
  return (
    state === JobState.CREATED ||
    state === JobState.IMPORTING ||
    state === JobState.DEEP_HISTORY ||
    state === JobState.MEDIA
  );
}

export interface JobActions {
  pause: boolean;
  resume: boolean;
  runAgain: boolean;
  retryFailed: boolean;
}

/** The actions that make sense for a job. */
export function jobActions(job: Pick<Job, "state" | "paused" | "config">, p?: JobProgress) {
  const snapshot = job.config?.mode === JobMode.SNAPSHOT;
  return {
    pause: !job.paused,
    resume: job.paused,
    runAgain: snapshot && (job.state === JobState.DONE || job.state === JobState.FAILED),
    retryFailed: (p?.media?.failed ?? 0n) > 0n,
  } satisfies JobActions;
}

/** Whole percent (0 to 100). Zero total gives 0. */
export function percent(done: bigint | number, total: bigint | number): number {
  const t = Number(total);
  if (t <= 0) return 0;
  return Math.max(0, Math.min(100, Math.round((Number(done) / t) * 100)));
}

/** The files that count for the media bar: all except skipped. */
export function mediaTotal(c: MediaCounts | undefined): bigint {
  if (!c) return 0n;
  return c.pending + c.stored + c.failed + c.unavailable;
}

/** The share of media files that reached a final state. */
export function mediaDonePercent(c: MediaCounts | undefined): number {
  if (!c) return 0;
  return percent(c.stored + c.failed + c.unavailable, mediaTotal(c));
}

/** The share of messages that are sealed into compressed segments. */
export function sealedPercent(p: JobProgress | undefined): number {
  if (!p) return 0;
  return percent(p.sealedMessages, p.sealedMessages + p.stagedMessages);
}

/** Wait time before the progress stream is opened again. 1 s, 2 s, ... at most 30 s. */
export function reconnectDelayMs(attempt: number): number {
  return Math.min(30_000, 1000 * 2 ** Math.max(0, attempt));
}

/** The URL of a media file (served by the backend, needs the session cookie). */
export function mediaUrl(id: bigint, download = false): string {
  return `/files/media/${id}${download ? "?download=1" : ""}`;
}
