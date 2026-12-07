import { type Locator, type Page, expect } from "@playwright/test";

/** Labels of the content checkboxes in the backup dialog. */
export type ContentLabel =
  | "Photos"
  | "Videos (including GIFs)"
  | "Video notes"
  | "Voice notes"
  | "Audio files"
  | "Documents"
  | "Stickers"
  | "Profile pictures";

const ALL_OPTIONAL: ContentLabel[] = [
  "Photos",
  "Videos (including GIFs)",
  "Video notes",
  "Voice notes",
  "Audio files",
  "Documents",
  "Stickers",
  "Profile pictures",
];

/** Opens the chat list of an account and selects chats by name. */
export async function selectChats(page: Page, accountId: number, names: string[]) {
  await page.goto(`/accounts/${accountId}/chats`);
  for (const name of names) {
    await page.getByRole("checkbox", { name: `Select ${name}` }).check();
  }
  await expect(page.getByTestId("selection-bar")).toContainText(`${names.length} selected`);
}

/**
 * Fills the content list of an open backup dialog: only the labels in `keep`
 * are on (messages are always on).
 */
export async function chooseContent(dialog: Locator, keep: ContentLabel[]) {
  for (const label of ALL_OPTIONAL) {
    const box = dialog.getByRole("checkbox", { name: label });
    if (keep.includes(label)) await box.check();
    else await box.uncheck();
  }
}

/**
 * The state badge ("Live", "Done", ...) of the job row of a chat. The jobs
 * page lists the jobs of all accounts, so the row is found by the chat name
 * and the account name (the push name, unique for each fake account).
 */
export function jobRow(page: Page, accountName: string, chatName: string): Locator {
  return page.getByTestId("job-row").filter({ hasText: accountName }).filter({ hasText: chatName });
}

export function jobState(page: Page, accountName: string, chatName: string): Locator {
  return jobRow(page, accountName, chatName).getByTestId("job-state");
}

/** The message bubbles of the chat viewer, oldest first. */
export function bubbles(page: Page): Locator {
  return page.getByTestId("bubble");
}

/** Opens a chat in the viewer through the chat list. */
export async function openChat(page: Page, accountId: number, name: string) {
  await page.goto(`/accounts/${accountId}/chats`);
  await page.getByTestId("chat-link").filter({ hasText: name }).click();
  await expect(page.getByRole("heading", { name })).toBeVisible();
  await expect(page.getByTestId("message-list")).toBeVisible();
}
