import { expect, test } from "../lib/test.ts";
import { jobRow, jobState } from "../lib/ui.ts";

// The photo of the chat "Dave Retry" has an expired download link (HTTP 410).
// The app asks the phone for a new link (media retry). The phone answers
// through the control API of the fake.
test.describe("a photo with an expired download link", () => {
  test.beforeEach(async ({ control }) => {
    await control.mediaMode("dave-expired.png", "expired");
  });

  async function startSnapshot(api: import("../lib/api.ts").Api, accountId: number, name: string) {
    const chat = await api.chatByName(accountId, name);
    await api.createJobs([chat.id], {
      mode: "JOB_MODE_SNAPSHOT",
      kinds: ["CONTENT_KIND_TEXT", "CONTENT_KIND_PHOTOS"],
    });
    return chat;
  }

  test("ends as Unavailable when the phone does not have the file", async ({
    page,
    api,
    control,
    synced,
    fx,
  }) => {
    const dave = fx.chats.find((c) => c.name === "Dave Retry")!;
    const photo = dave.messages.find((m) => m.media)!;
    const chat = await startSnapshot(api, synced.account_id, dave.name);

    // The download fails with 410 and the app sends a media retry request.
    await expect
      .poll(async () => (await control.retries()).map((r) => r.message_id), { timeout: 60_000 })
      .toEqual([photo.id]);
    expect((await control.downloads()).some((d) => !d.ok && d.error?.includes("410"))).toBe(true);

    // While the phone has not answered, the file is "Retry requested" and the job waits.
    await page.goto(`/chats/${chat.id}`);
    await expect(page.getByTestId("media-state")).toHaveText("Retry requested");
    await page.goto("/jobs");
    await expect(jobState(page, synced.push_name, dave.name)).not.toHaveText("Done");

    // The phone says that it does not have the file.
    await control.mediaRetry(synced.account_id, dave.jid, photo.id, "not_found");
    await page.goto(`/chats/${chat.id}`);
    await expect(page.getByTestId("media-state")).toHaveText("Unavailable");
    await expect(page.getByTestId("media-image")).toHaveCount(0);
    // The text messages are saved anyway.
    await expect(page.getByTestId("message-list")).toContainText("This photo is old");
    await expect(page.getByTestId("message-list")).toContainText("Can you still see it?");

    // The job is done: a file that cannot be had does not block it.
    await page.goto("/jobs");
    await expect(jobState(page, synced.push_name, dave.name)).toHaveText("Done", {
      timeout: 60_000,
    });
    await expect(jobRow(page, synced.push_name, dave.name)).toContainText("1 gone");
  });

  test("is stored when the phone sends a new link", async ({ page, api, control, synced, fx }) => {
    const dave = fx.chats.find((c) => c.name === "Dave Retry")!;
    const photo = dave.messages.find((m) => m.media)!;
    const chat = await startSnapshot(api, synced.account_id, dave.name);

    await expect.poll(async () => (await control.retries()).length, { timeout: 60_000 }).toBe(1);

    await control.mediaRetry(synced.account_id, dave.jid, photo.id, "success");
    await page.goto(`/chats/${chat.id}`);
    // The download with the new link works.
    await expect(page.getByTestId("media-image")).toHaveCount(1, { timeout: 30_000 });
    await expect
      .poll(() =>
        page
          .getByTestId("media-image")
          .evaluate((el: HTMLImageElement) => el.complete && el.naturalWidth > 0),
      )
      .toBe(true);
    await page.goto("/jobs");
    await expect(jobState(page, synced.push_name, dave.name)).toHaveText("Done", {
      timeout: 60_000,
    });
  });
});
