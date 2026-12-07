import { createClient } from "@connectrpc/connect";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AccountService } from "@/gen/wabkp/v1/account_pb";
import { AuthService } from "@/gen/wabkp/v1/auth_pb";

// The setup file replaces the transport of lib/rpc. This test needs the real one.
const rpc = await vi.importActual<typeof import("@/lib/rpc")>("@/lib/rpc");

function unauthenticated() {
  return new Response(JSON.stringify({ code: "unauthenticated", message: "not authenticated" }), {
    status: 401,
    headers: { "content-type": "application/json" },
  });
}

describe("unauthenticated interceptor", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    rpc.setUnauthenticatedHandler(() => {});
  });

  it("calls the handler when a normal call fails with unauthenticated", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => unauthenticated()),
    );
    const handler = vi.fn();
    rpc.setUnauthenticatedHandler(handler);

    await expect(createClient(AccountService, rpc.transport).listAccounts({})).rejects.toThrow();
    expect(handler).toHaveBeenCalledTimes(1);
  });

  it("does not call the handler for Login and GetMe, they handle the error themselves", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => unauthenticated()),
    );
    const handler = vi.fn();
    rpc.setUnauthenticatedHandler(handler);
    const auth = createClient(AuthService, rpc.transport);

    await expect(auth.login({ username: "a", password: "b" })).rejects.toThrow();
    await expect(auth.getMe({})).rejects.toThrow();
    expect(handler).not.toHaveBeenCalled();
  });

  it("sends the cookie with every call", async () => {
    const fetchMock = vi.fn(
      async () => new Response("{}", { headers: { "content-type": "application/json" } }),
    );
    vi.stubGlobal("fetch", fetchMock);
    await createClient(AccountService, rpc.transport).listAccounts({});
    const init = (fetchMock.mock.calls[0] as unknown as [unknown, RequestInit])[1];
    expect(init.credentials).toBe("include");
  });
});
