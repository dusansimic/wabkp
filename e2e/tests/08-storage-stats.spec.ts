import type { Page } from "@playwright/test";
import { expect, test } from "../lib/test.ts";

/** The text of the "Sealed" line and the raw size of the storage card (all accounts). */
async function readCard(page: Page) {
  await page.goto("/");
  const card = page.getByTestId("storage-card");
  await expect(card.getByTestId("raw-bytes")).toBeVisible();
  return {
    sealed: await card
      .locator("dd")
      .filter({ hasText: /messages in/ })
      .innerText(),
    raw: await card.getByTestId("raw-bytes").innerText(),
    text: await card.innerText(),
  };
}

test("the storage card on the overview page changes after a backup", async ({
  page,
  api,
  synced,
  fx,
}) => {
  const alice = fx.chats.find((c) => c.name === "Alice Example")!;
  // The new account has no data yet. The numbers of the account are exact.
  const mine = await api.storageStats(synced.account_id);
  expect(Number(mine.sealedMessages ?? 0)).toBe(0);
  expect(mine.media ?? []).toHaveLength(0);
  const before = await readCard(page);

  const chat = await api.chatByName(synced.account_id, alice.name);
  await api.createJobs([chat.id], {
    mode: "JOB_MODE_SNAPSHOT",
    kinds: ["CONTENT_KIND_TEXT", "CONTENT_KIND_PHOTOS"],
  });
  await expect
    .poll(async () => (await api.listJobs(synced.account_id))[0]?.state, { timeout: 60_000 })
    .toBe("JOB_STATE_DONE");

  // The messages are compressed into a segment after the media are final.
  // The reaction, the edit and the delete are rows of their own: 14 messages.
  await expect
    .poll(async () => Number((await api.storageStats(synced.account_id)).sealedMessages ?? 0), {
      timeout: 60_000,
    })
    .toBe(alice.messages.length);
  const after = await api.storageStats(synced.account_id);
  expect(Number(after.messageRawBytes)).toBeGreaterThan(0);
  expect(Number(after.messageStoredBytes)).toBeGreaterThan(0);
  expect(after.mediaStateCounts?.stored).toBe("1");
  expect(after.media).toEqual([expect.objectContaining({ kind: "image", storedCount: "1" })]);

  // The card shows the change (it reads the numbers of all accounts).
  await expect
    .poll(async () => (await readCard(page)).sealed, { timeout: 30_000 })
    .not.toBe(before.sealed);
  const card = await readCard(page);
  expect(card.raw).not.toBe("0 B");
  expect(card.text).toMatch(/image\s+\d+ files/i);
});
