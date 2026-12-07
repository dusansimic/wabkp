import { request } from "@playwright/test";

// Logs in once through the API and saves the session cookie. Tests start with
// this session. The auth tests use their own browser contexts.
export default async function globalSetup() {
  const baseURL = process.env.E2E_BASE_URL;
  const outputDir = process.env.E2E_OUTPUT_DIR;
  if (!baseURL || !outputDir) {
    throw new Error("E2E_BASE_URL and E2E_OUTPUT_DIR are not set. Run: mise run test:e2e");
  }
  const ctx = await request.newContext({ baseURL });
  const res = await ctx.post("/wabkp.v1.AuthService/Login", {
    data: {
      username: process.env.E2E_ADMIN_USER ?? "admin",
      password: process.env.E2E_ADMIN_PASSWORD ?? "",
    },
  });
  if (!res.ok()) throw new Error(`login failed: ${res.status()} ${await res.text()}`);
  await ctx.storageState({ path: `${outputDir}/auth.json` });
  await ctx.dispose();
}
