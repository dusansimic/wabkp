import { expect, test } from "../lib/test.ts";
import { bubbles, jobState, openChat } from "../lib/ui.ts";

test("a continuous backup saves live messages", async ({ page, api, control, synced, fx }) => {
  const alice = fx.chats.find((c) => c.name === "Alice Example")!;
  const chat = await api.chatByName(synced.account_id, alice.name);
  await api.createJobs([chat.id], {
    mode: "JOB_MODE_CONTINUOUS",
    kinds: ["CONTENT_KIND_TEXT", "CONTENT_KIND_PHOTOS"],
  });

  // The job imports the history, then it waits for live messages.
  await page.goto("/jobs");
  await expect(jobState(page, synced.push_name, alice.name)).toHaveText("Live", {
    timeout: 60_000,
  });

  await openChat(page, synced.account_id, alice.name);
  await expect(bubbles(page)).toHaveCount(11);
  await expect(page.getByTestId("message-list")).not.toContainText("Live hello from the phone");

  // A new message arrives from the phone. The viewer loads the messages when
  // it opens (it does not push), so the page is loaded again.
  await control.liveMessage(synced.account_id, {
    chat: alice.jid,
    sender: alice.jid,
    push_name: alice.name,
    text: "Live hello from the phone",
  });
  await expect
    .poll(
      async () => {
        await page.reload();
        await expect(page.getByTestId("message-list")).toBeVisible();
        return bubbles(page).count();
      },
      { timeout: 30_000, message: "the live message shows up after a reload" },
    )
    .toBe(12);
  await expect(bubbles(page).last()).toContainText("Live hello from the phone");

  // A live photo is downloaded too (photos are on).
  await control.liveMessage(synced.account_id, {
    chat: alice.jid,
    sender: alice.jid,
    push_name: alice.name,
    text: "Live photo",
    media: "group-whiteboard.png",
  });
  await expect
    .poll(
      async () => {
        await page.reload();
        await expect(page.getByTestId("message-list")).toBeVisible();
        return page.getByTestId("media-image").count();
      },
      { timeout: 30_000, message: "the live photo is stored and shown" },
    )
    .toBe(2);
  await expect(bubbles(page).last()).toContainText("Live photo");

  // Back on the chat list the job still says "Live".
  await page.goto(`/accounts/${synced.account_id}/chats`);
  await expect(
    page.getByTestId("chat-row").filter({ hasText: alice.name }).getByTestId("chat-job-state"),
  ).toHaveText("Live");
});
