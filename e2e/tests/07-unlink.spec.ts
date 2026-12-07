import { strFromU8 } from "fflate";
import { exportAndDownload } from "../lib/exports.ts";
import { expect, test } from "../lib/test.ts";
import { bubbles, openChat } from "../lib/ui.ts";

test("an unlinked account keeps its backed up data", async ({ page, api, control, synced, fx }) => {
  const alice = fx.chats.find((c) => c.name === "Alice Example")!;
  const chat = await api.chatByName(synced.account_id, alice.name);
  await api.createJobs([chat.id], {
    mode: "JOB_MODE_SNAPSHOT",
    kinds: ["CONTENT_KIND_TEXT", "CONTENT_KIND_PHOTOS"],
  });
  await expect
    .poll(async () => (await api.listJobs(synced.account_id))[0]?.state, { timeout: 60_000 })
    .toBe("JOB_STATE_DONE");

  // The phone removes the linked device.
  await control.logout(synced.account_id);

  // The accounts page shows the unlinked state. The unlink button is gone.
  await page.goto("/accounts");
  const card = page.getByTestId("account-card").filter({ hasText: synced.push_name });
  await expect(card.getByTestId("account-status")).toHaveText("Unlinked");
  await expect(card.getByRole("button", { name: "Unlink" })).toHaveCount(0);
  await expect(card.getByRole("button", { name: "Delete" })).toBeVisible();
  // A banner warns about it on every page.
  await expect(page.getByTestId("banner-unlinked")).toContainText("Account unlinked");

  // The chat list and the saved messages are still there.
  await openChat(page, synced.account_id, alice.name);
  await expect(bubbles(page)).toHaveCount(11);
  await expect(page.getByTestId("message-list")).toContainText("Hello from Alice");
  await expect(page.getByTestId("media-image")).toHaveCount(1);
  await expect
    .poll(() =>
      page
        .getByTestId("media-image")
        .evaluate((el: HTMLImageElement) => el.complete && el.naturalWidth > 0),
    )
    .toBe(true);

  // The chat can still be exported.
  const zip = await exportAndDownload(page, synced.account_id, alice.name, "JSON");
  const path = Object.keys(zip).find((n) => /^chats\/[^/]+\/messages\.json$/.test(n));
  expect(path).toBeDefined();
  const messages = JSON.parse(strFromU8(zip[path!]!)) as { text?: string }[];
  expect(messages.map((m) => m.text)).toContain("Hello from Alice");
});
