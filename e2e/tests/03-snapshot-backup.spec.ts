import { createHash } from "node:crypto";
import { expect, test } from "../lib/test.ts";
import { bubbles, chooseContent, jobRow, jobState, selectChats } from "../lib/ui.ts";

test("a snapshot backup of two chats saves messages and photos only", async ({
  page,
  control,
  synced,
  fx,
}) => {
  const alice = fx.chats.find((c) => c.name === "Alice Example")!;
  const group = fx.chats.find((c) => c.name === "Project Group")!;

  await selectChats(page, synced.account_id, [alice.name, group.name]);
  await page.getByRole("button", { name: "Back up 2 chats" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText("Back up 2 chats")).toBeVisible();
  await dialog.getByRole("radio", { name: /Snapshot/ }).check();
  // Messages are always saved. Choose photos only.
  await expect(dialog.getByRole("checkbox", { name: "Messages" })).toBeDisabled();
  await chooseContent(dialog, ["Photos"]);
  await dialog.getByRole("button", { name: "Start backup" }).click();

  // The jobs page shows both jobs. They end in "Done".
  await expect(page).toHaveURL(/\/jobs$/);
  await expect(page.getByTestId("job-row").filter({ hasText: synced.push_name })).toHaveCount(2);
  await expect(jobState(page, synced.push_name, alice.name)).toHaveText("Done", {
    timeout: 60_000,
  });
  await expect(jobState(page, synced.push_name, group.name)).toHaveText("Done", {
    timeout: 60_000,
  });

  // Only the photos were downloaded. Voice note, video, document and sticker were not.
  const photos = [...alice.messages, ...group.messages]
    .filter((m) => m.media?.kind === "image")
    .map((m) => m.media!.direct_path);
  const downloaded = (await control.downloads()).filter((d) => d.ok).map((d) => d.direct_path);
  expect(downloaded.sort()).toEqual(photos.sort());

  // The chat viewer: messages in order with the right text.
  await jobRow(page, synced.push_name, alice.name).getByRole("link", { name: alice.name }).click();
  await expect(page.getByRole("heading", { name: alice.name })).toBeVisible();
  await expect(bubbles(page)).toHaveCount(11);
  const texts = await bubbles(page).allInnerTexts();
  const expectedOrder = [
    "Hello from Alice",
    "Hi Alice, how are you?",
    "Doing great, thanks!",
    "Glad to hear that",
    "Sunset at the lake",
    "Draft without a typo", // the edit replaced the first text
    "Please delete this",
    "Voice message",
    "Meeting notes",
    "Short clip",
    "Sticker",
  ];
  expectedOrder.forEach((text, i) => expect(texts[i], `bubble ${i + 1}`).toContain(text));
  // The edited text replaced the old one.
  expect(texts.join("\n")).not.toContain("Draft with a typo");

  // A reply shows the quoted message.
  await expect(page.getByTestId("reply-quote")).toContainText("Doing great, thanks!");
  // The reaction is on the message that it belongs to.
  await expect(
    bubbles(page).filter({ hasText: "Hi Alice, how are you?" }).getByTestId("reactions"),
  ).toContainText("👍");
  await expect(page.getByTestId("edited-mark")).toHaveCount(1);
  await expect(page.getByTestId("deleted-mark")).toHaveCount(1);

  // The photo renders through /files/media and has the fixture content.
  const image = page.getByTestId("media-image");
  await expect(image).toHaveCount(1);
  await expect(image).toHaveAttribute("src", /^\/files\/media\/\d+/);
  await expect
    .poll(() => image.evaluate((el: HTMLImageElement) => el.complete && el.naturalWidth > 0))
    .toBe(true);
  const src = (await image.getAttribute("src"))!;
  const res = await page.request.get(src);
  expect(res.status()).toBe(200);
  const sunset = alice.messages.find((m) => m.media?.kind === "image")!.media!;
  expect(
    createHash("sha256")
      .update(await res.body())
      .digest("hex"),
  ).toBe(sunset.sha256);

  // The other kinds were not saved: placeholders with the state "Skipped".
  const skipped = page.getByTestId("media-placeholder");
  await expect(skipped).toHaveCount(4);
  await expect(page.getByTestId("media-state").filter({ hasText: "Skipped" })).toHaveCount(4);
  await expect(page.getByTestId("media-audio")).toHaveCount(0);
  await expect(page.getByTestId("media-video")).toHaveCount(0);

  // The group: senders are named, the photo is there.
  await page.goto("/jobs");
  await jobRow(page, synced.push_name, group.name).getByRole("link", { name: group.name }).click();
  await expect(page.getByRole("heading", { name: group.name })).toBeVisible();
  await expect(bubbles(page)).toHaveCount(4);
  await expect(bubbles(page).first()).toContainText("Bob Builder");
  await expect(bubbles(page).first()).toContainText("Welcome to the project group");
  await expect(bubbles(page).nth(1)).toContainText("Carol Singer");
  await expect(page.getByTestId("media-image")).toHaveCount(1);
});
