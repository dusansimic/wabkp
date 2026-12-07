import { type Browser, type Page, expect, test } from "@playwright/test";

// The auth tests use fresh browser contexts without the shared session.
test.use({ storageState: { cookies: [], origins: [] } });

const user = process.env.E2E_ADMIN_USER ?? "admin";
const password = process.env.E2E_ADMIN_PASSWORD ?? "";

async function logIn(page: Page, pass = password) {
  await page.goto("/login");
  await page.getByLabel("Username").fill(user);
  await page.getByLabel("Password").fill(pass);
  await page.getByRole("button", { name: "Log in" }).click();
}

// browser.newContext() does not use the "use" options of the config, so the
// base URL is passed here. The context has no session.
async function newDevice(browser: Browser, baseURL: string | undefined, userAgent: string) {
  const context = await browser.newContext({ baseURL, userAgent });
  return { context, page: await context.newPage() };
}

test("a protected page sends you to the login page", async ({ page }) => {
  await page.goto("/jobs");
  await expect(page).toHaveURL(/\/login\?next=%2Fjobs/);
});

test("a wrong password shows an error and stays on the login page", async ({ page }) => {
  await logIn(page, "this-is-not-the-password");
  await expect(page.getByText("invalid username or password")).toBeVisible();
  await expect(page).toHaveURL(/\/login/);
});

test("login opens the overview and logout ends the session", async ({ page }) => {
  await logIn(page);
  await expect(page).toHaveURL(/\/$/);
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
  await expect(page.getByTestId("username")).toHaveText(user);

  await page.getByRole("button", { name: "Log out" }).click();
  await expect(page).toHaveURL(/\/login/);

  // The session is gone: a protected page needs a login again.
  await page.goto("/settings");
  await expect(page).toHaveURL(/\/login\?next=%2Fsettings/);
});

test("revoking another session logs that device out", async ({ browser, baseURL }) => {
  const first = await newDevice(browser, baseURL, "E2E-First-Device/1.0");
  const second = await newDevice(browser, baseURL, "E2E-Second-Device/1.0");
  try {
    await logIn(first.page);
    await expect(first.page.getByRole("heading", { name: "Overview" })).toBeVisible();
    await logIn(second.page);
    await expect(second.page.getByRole("heading", { name: "Overview" })).toBeVisible();

    // The first device lists its sessions. Its own row is marked.
    await first.page.goto("/settings");
    const own = first.page.locator("tr", { has: first.page.getByTitle("E2E-First-Device/1.0") });
    await expect(own.getByText("this device")).toBeVisible();
    const other = first.page.locator("tr", { has: first.page.getByTitle("E2E-Second-Device/1.0") });
    await expect(other).toBeVisible();
    await expect(other.getByRole("button", { name: "Revoke" })).toBeEnabled();
    await expect(own.getByRole("button", { name: "Revoke" })).toBeDisabled();

    await other.getByRole("button", { name: "Revoke" }).click();
    await expect(first.page.getByText("Session revoked.")).toBeVisible();
    await expect(other).toHaveCount(0);

    // The second device is logged out at its next request.
    await second.page.goto("/accounts");
    await expect(second.page).toHaveURL(/\/login/);
    // The first device stays logged in.
    await first.page.reload();
    await expect(first.page.getByRole("heading", { name: "Settings" })).toBeVisible();
  } finally {
    await first.context.close();
    await second.context.close();
  }
});
