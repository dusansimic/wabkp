import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { ContentKind } from "@/gen/wabkp/v1/backup_pb";
import { ExportFormat, ExportSchema, ExportState } from "@/gen/wabkp/v1/export_pb";
import {
  anyBusy,
  chatsSummary,
  defaultExportValues,
  exportDownloadUrl,
  exportPercent,
  exportStateStyle,
  isExportBusy,
  toExportRequest,
  toggleIn,
  validateExport,
} from "./exports";

const order = [ExportFormat.HTML, ExportFormat.JSON, ExportFormat.TXT];

test("toggleIn keeps the order of the options", () => {
  expect(toggleIn([ExportFormat.TXT], ExportFormat.HTML, true, order)).toEqual([
    ExportFormat.HTML,
    ExportFormat.TXT,
  ]);
  expect(toggleIn([ExportFormat.HTML, ExportFormat.TXT], ExportFormat.HTML, false, order)).toEqual([
    ExportFormat.TXT,
  ]);
});

test("validateExport needs a chat and a format", () => {
  const ok = defaultExportValues([1n]);
  expect(validateExport(ok)).toBeUndefined();
  expect(validateExport({ ...ok, chatIds: [] })).toMatch(/chat/);
  expect(validateExport({ ...ok, formats: [] })).toMatch(/format/);
  expect(
    validateExport({ ...ok, from: new Date("2026-02-01"), to: new Date("2026-01-01") }),
  ).toMatch(/before/);
});

test("the default export has all kinds and the HTML format", () => {
  const v = defaultExportValues([2n]);
  expect(v.formats).toEqual([ExportFormat.HTML]);
  expect(v.kinds).toContain(ContentKind.STICKERS);
  expect(v.kinds).not.toContain(ContentKind.PROFILE_PICTURES);
});

test("toExportRequest covers whole days", () => {
  const req = toExportRequest({
    ...defaultExportValues([1n, 2n]),
    from: new Date(2026, 0, 5, 15, 30),
    to: new Date(2026, 0, 6, 8, 0),
  });
  expect(req.chatIds).toEqual([1n, 2n]);
  const from = new Date(Number(req.from!.seconds) * 1000);
  const to = new Date(Number(req.to!.seconds) * 1000);
  expect([from.getHours(), from.getMinutes()]).toEqual([0, 0]);
  expect([to.getHours(), to.getMinutes()]).toEqual([23, 59]);
  expect(req.timeZone).toBe(Intl.DateTimeFormat().resolvedOptions().timeZone);
});

test("busy states and polling", () => {
  expect(isExportBusy(ExportState.QUEUED)).toBe(true);
  expect(isExportBusy(ExportState.RUNNING)).toBe(true);
  expect(isExportBusy(ExportState.DONE)).toBe(false);
  expect(isExportBusy(ExportState.FAILED)).toBe(false);
  expect(anyBusy(undefined)).toBe(false);
  expect(anyBusy([{ state: ExportState.DONE }, { state: ExportState.RUNNING }])).toBe(true);
  expect(anyBusy([{ state: ExportState.FAILED }])).toBe(false);
});

test("exportPercent counts finished chats", () => {
  const chats = [
    { id: 1n, name: "a" },
    { id: 2n, name: "b" },
    { id: 3n, name: "c" },
    { id: 4n, name: "d" },
  ];
  const e = (state: ExportState, chatsDone: number) =>
    create(ExportSchema, { state, chats, chatsDone });
  expect(exportPercent(e(ExportState.RUNNING, 1))).toBe(25);
  expect(exportPercent(e(ExportState.QUEUED, 0))).toBe(0);
  expect(exportPercent(e(ExportState.DONE, 4))).toBe(100);
  expect(exportPercent(create(ExportSchema, { state: ExportState.RUNNING }))).toBe(0);
});

test("chatsSummary shortens long lists", () => {
  expect(chatsSummary([{ name: "A" }])).toBe("A");
  expect(chatsSummary([{ name: "A" }, { name: "" }])).toBe("A, Unnamed chat");
  expect(chatsSummary([{ name: "A" }, { name: "B" }, { name: "C" }, { name: "D" }])).toBe(
    "A, B +2",
  );
});

test("state badge labels and download url", () => {
  expect(exportStateStyle(ExportState.FAILED).label).toBe("Failed");
  expect(exportStateStyle(ExportState.DONE).label).toBe("Done");
  expect(exportDownloadUrl({ id: 7n, downloadPath: "" })).toBe("/files/exports/7");
  expect(exportDownloadUrl({ id: 7n, downloadPath: "/files/exports/7" })).toBe("/files/exports/7");
});
