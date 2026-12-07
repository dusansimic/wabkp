import { readFile } from "node:fs/promises";
import { type Locator, type Page, expect } from "@playwright/test";
import { unzipSync } from "fflate";
import { selectChats } from "./ui.ts";

export type Format = "HTML" | "JSON" | "TXT";

export const ALL_KINDS = [
  "CONTENT_KIND_TEXT",
  "CONTENT_KIND_PHOTOS",
  "CONTENT_KIND_VIDEOS",
  "CONTENT_KIND_VIDEO_NOTES",
  "CONTENT_KIND_VOICE_NOTES",
  "CONTENT_KIND_AUDIO_FILES",
  "CONTENT_KIND_DOCUMENTS",
  "CONTENT_KIND_STICKERS",
];

/** Makes an export of the chat in one format and downloads the ZIP file through the UI. */
export async function exportAndDownload(
  page: Page,
  accountId: number,
  chatName: string,
  format: Format,
) {
  await selectChats(page, accountId, [chatName]);
  await page.getByRole("button", { name: "Export" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText("New export")).toBeVisible();
  const formats: Format[] = ["HTML", "JSON", "TXT"];
  for (const f of formats) {
    const box: Locator = dialog.getByRole("checkbox", { name: new RegExp(`^${f}`) });
    if (f === format) await box.check();
    else await box.uncheck();
  }
  await dialog.getByRole("button", { name: "Start export" }).click();

  // The exports page lists the newest export first.
  await expect(page).toHaveURL(/\/exports$/);
  const row = page.getByTestId("export-row").first();
  await expect(row.getByTestId("export-state")).toHaveText("Done", { timeout: 60_000 });
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    row.getByTestId("export-download").click(),
  ]);
  expect(download.suggestedFilename()).toMatch(/\.zip$/);
  const bytes = await readFile(await download.path());
  return unzipSync(new Uint8Array(bytes));
}
