import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "vitest";
import {
  ContentKind,
  JobConfigSchema,
  JobMode,
  JobProgressSchema,
  JobSchema,
  JobState,
  MediaCountsSchema,
} from "@/gen/wabkp/v1/backup_pb";
import {
  CONTENT_OPTIONS,
  defaultFormValues,
  fromJobConfig,
  jobActions,
  jobStateStyle,
  mediaDonePercent,
  mediaUrl,
  percent,
  reconnectDelayMs,
  sealedPercent,
  toggleKind,
  toJobConfig,
  validateRange,
} from "./jobs";

describe("checklist", () => {
  test("defaults: text on and locked, stickers and profile pictures off", () => {
    const d = defaultFormValues();
    expect(d.kinds).toContain(ContentKind.TEXT);
    expect(d.kinds).toContain(ContentKind.PHOTOS);
    expect(d.kinds).not.toContain(ContentKind.STICKERS);
    expect(d.kinds).not.toContain(ContentKind.PROFILE_PICTURES);
    expect(CONTENT_OPTIONS.find((o) => o.kind === ContentKind.TEXT)?.locked).toBe(true);
    expect(d.mode).toBe("continuous");
    expect(d.fetchOlder).toBe(false);
  });

  test("the text kind cannot be turned off", () => {
    expect(toggleKind([ContentKind.TEXT, ContentKind.PHOTOS], ContentKind.TEXT, false)).toContain(
      ContentKind.TEXT,
    );
  });

  test("toggle adds and removes a kind in checklist order", () => {
    const on = toggleKind([ContentKind.TEXT, ContentKind.VIDEOS], ContentKind.PHOTOS, true);
    expect(on).toEqual([ContentKind.TEXT, ContentKind.PHOTOS, ContentKind.VIDEOS]);
    expect(toggleKind(on, ContentKind.VIDEOS, false)).toEqual([
      ContentKind.TEXT,
      ContentKind.PHOTOS,
    ]);
  });
});

describe("config", () => {
  test("form values become a config with whole days", () => {
    const c = toJobConfig({
      mode: "snapshot",
      kinds: [ContentKind.PHOTOS],
      from: new Date(2026, 0, 10, 15, 30),
      to: new Date(2026, 0, 12, 8, 0),
      fetchOlder: true,
    });
    expect(c.mode).toBe(JobMode.SNAPSHOT);
    expect(c.kinds).toEqual([ContentKind.TEXT, ContentKind.PHOTOS]);
    expect(c.fetchOlder).toBe(true);
    const from = new Date(Number(c.from!.seconds) * 1000);
    const to = new Date(Number(c.to!.seconds) * 1000);
    expect([from.getHours(), from.getMinutes()]).toEqual([0, 0]);
    expect([to.getHours(), to.getMinutes()]).toEqual([23, 59]);
  });

  test("no date range gives no timestamps, and a config converts back", () => {
    const c = toJobConfig(defaultFormValues());
    expect(c.from).toBeUndefined();
    expect(c.to).toBeUndefined();
    const back = fromJobConfig(
      create(JobConfigSchema, { mode: JobMode.SNAPSHOT, kinds: [ContentKind.STICKERS] }),
    );
    expect(back.mode).toBe("snapshot");
    expect(back.kinds).toEqual([ContentKind.TEXT, ContentKind.STICKERS]);
  });

  test("range check", () => {
    expect(validateRange(new Date(2026, 1, 2), new Date(2026, 1, 1))).toMatch(/before/);
    expect(validateRange(new Date(2026, 1, 1), new Date(2026, 1, 1))).toBeUndefined();
    expect(validateRange(undefined, new Date())).toBeUndefined();
  });
});

describe("job display", () => {
  test("a paused job shows Paused, whatever its state", () => {
    expect(jobStateStyle(JobState.LIVE, true).label).toBe("Paused");
    expect(jobStateStyle(JobState.LIVE).label).toBe("Live");
    expect(jobStateStyle(JobState.DEEP_HISTORY).label).toBe("Older history");
  });

  test("actions depend on state, mode and failed media", () => {
    const snap = create(JobSchema, {
      state: JobState.DONE,
      config: create(JobConfigSchema, { mode: JobMode.SNAPSHOT }),
    });
    expect(jobActions(snap)).toMatchObject({
      pause: true,
      resume: false,
      runAgain: true,
      retryFailed: false,
    });
    const cont = create(JobSchema, {
      state: JobState.LIVE,
      paused: true,
      config: create(JobConfigSchema, { mode: JobMode.CONTINUOUS }),
    });
    const prog = create(JobProgressSchema, { media: create(MediaCountsSchema, { failed: 2n }) });
    expect(jobActions(cont, prog)).toMatchObject({
      pause: false,
      resume: true,
      runAgain: false,
      retryFailed: true,
    });
  });

  test("percent helpers", () => {
    expect(percent(1n, 4n)).toBe(25);
    expect(percent(0, 0)).toBe(0);
    expect(percent(9, 3)).toBe(100);
    const media = create(MediaCountsSchema, { stored: 3n, pending: 1n, failed: 1n, skipped: 50n });
    expect(mediaDonePercent(media)).toBe(80);
    expect(
      sealedPercent(create(JobProgressSchema, { sealedMessages: 30n, stagedMessages: 10n })),
    ).toBe(75);
  });

  test("reconnect delay grows and stops at 30 s", () => {
    expect([0, 1, 2, 3].map(reconnectDelayMs)).toEqual([1000, 2000, 4000, 8000]);
    expect(reconnectDelayMs(20)).toBe(30_000);
  });

  test("media url", () => {
    expect(mediaUrl(7n)).toBe("/files/media/7");
    expect(mediaUrl(7n, true)).toBe("/files/media/7?download=1");
  });
});
