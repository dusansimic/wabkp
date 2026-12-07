import { expect, test } from "../lib/test.ts";

test("link an account with a QR code, then the history sync fills the chat list", async ({
  page,
  control,
  fx,
}) => {
  await page.goto("/accounts/new");
  await expect(page.getByRole("heading", { name: "Link a WhatsApp account" })).toBeVisible();
  // The fake WhatsApp gives a QR code as soon as the app asks for it.
  await expect(page.getByTestId("qr-code")).toBeVisible();

  // The "phone" scans the code.
  const linked = await control.completePairing({ push_name: "QR Owner" });
  await expect(page.getByText("Account linked")).toBeVisible();
  await expect(page.getByText(/QR Owner \(.*\) is linked as a companion device/)).toBeVisible();

  await page.getByRole("link", { name: "Go to chats" }).click();
  await expect(page).toHaveURL(new RegExp(`/accounts/${linked.account_id}/chats$`));
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();

  // The history is not here yet: the progress bar shows and the list is empty.
  const progress = page.getByTestId("history-progress");
  await expect(progress).toBeVisible();
  await expect(progress).toContainText("0%");
  await expect(page.getByTestId("chat-row")).toHaveCount(0);

  // The first chunk: part of the chats. The second chunk ends the sync.
  await control.historySync(linked.account_id);
  await expect(progress).toBeHidden();
  const rows = page.getByTestId("chat-row");
  await expect(rows).toHaveCount(fx.chats.length);
  for (const chat of fx.chats) {
    await expect(page.getByTestId("chat-link").filter({ hasText: chat.name })).toBeVisible();
  }
  // Kinds: one group and the rest direct chats.
  await expect(
    rows.filter({ hasText: "Project Group" }).getByText("Group", { exact: true }),
  ).toBeVisible();
});

test("link an account with a pair code", async ({ page, control }) => {
  await page.goto("/accounts/new");
  await expect(page.getByTestId("qr-code")).toBeVisible();

  await page.getByRole("tab", { name: "Phone number" }).click();
  await page.getByLabel("Phone number of the WhatsApp account").fill("+49 151 1234 5678");
  await page.getByRole("button", { name: "Get pair code" }).click();
  await expect(page.getByTestId("pair-code")).toHaveText("WABK-2345");

  await control.completePairing({ push_name: "Code Owner" });
  await expect(page.getByText("Account linked")).toBeVisible();
  await expect(page.getByText(/Code Owner/)).toBeVisible();

  await page.goto("/accounts");
  const card = page.getByTestId("account-card").filter({ hasText: "Code Owner" });
  await expect(card.getByTestId("account-status")).toHaveText("Connected");
});
