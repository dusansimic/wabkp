import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { AuthService } from "@/gen/wabkp/v1/auth_pb";
import { Settings } from "@/routes/settings";
import { installBackend } from "@/test/backend";
import { renderAt } from "@/test/render";

function firstArg(fn: ReturnType<typeof vi.fn>): Record<string, unknown> {
  return (fn.mock.calls[0] as unknown[])[0] as Record<string, unknown>;
}

const now = timestampFromDate(new Date());
const sessions = [
  {
    id: "s1",
    current: true,
    ip: "10.0.0.1",
    userAgent: "Mozilla/5.0 (X11; Linux x86_64) Firefox/130.0",
    createdAt: now,
    lastSeenAt: now,
  },
  {
    id: "s2",
    current: false,
    ip: "10.0.0.2",
    userAgent: "Mozilla/5.0 (iPhone) Safari/605.1",
    createdAt: now,
    lastSeenAt: now,
  },
];

function setup(handlers: Record<string, unknown> = {}, list = sessions) {
  const listSessions = vi.fn(() => ({ sessions: list }));
  installBackend((r) => r.service(AuthService, { listSessions, ...handlers } as never));
  const view = renderAt(<Settings />, { route: "/settings" });
  return { listSessions, ...view };
}

async function fillPasswordForm(
  user: ReturnType<typeof setup>["user"],
  current: string,
  next: string,
  repeat: string,
) {
  if (current) await user.type(screen.getByLabelText("Current password"), current);
  if (next) await user.type(screen.getByLabelText("New password"), next);
  if (repeat) await user.type(screen.getByLabelText("Repeat new password"), repeat);
  await user.click(screen.getByRole("button", { name: "Change password" }));
}

describe("Settings: change password", () => {
  it("checks the fields before it calls the server", async () => {
    const changePassword = vi.fn(() => ({ revokedSessions: 0n }));
    const { user } = setup({ changePassword });

    await fillPasswordForm(user, "", "short", "other");

    expect(await screen.findByText("Enter your current password")).toBeInTheDocument();
    expect(screen.getByText("Use at least 8 characters")).toBeInTheDocument();
    expect(screen.getByText("Passwords do not match")).toBeInTheDocument();
    expect(changePassword).not.toHaveBeenCalled();
  });

  it("changes the password, resets the form and tells how many sessions ended", async () => {
    const changePassword = vi.fn(() => ({ revokedSessions: 2n }));
    const { user, listSessions } = setup({ changePassword });
    await screen.findByText("10.0.0.2");
    const before = listSessions.mock.calls.length;

    await fillPasswordForm(user, "old-password", "new-password-1", "new-password-1");

    await waitFor(() => expect(changePassword).toHaveBeenCalledTimes(1));
    expect(firstArg(changePassword)).toMatchObject({
      currentPassword: "old-password",
      newPassword: "new-password-1",
    });
    expect(
      await screen.findByText("Password changed. 2 other session(s) logged out."),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("Current password")).toHaveValue("");
    expect(screen.getByLabelText("New password")).toHaveValue("");
    // The session list loads again.
    await waitFor(() => expect(listSessions.mock.calls.length).toBeGreaterThan(before));
  });

  it("shows the server error for a wrong current password and keeps the input", async () => {
    const changePassword = vi.fn(() => {
      throw new ConnectError("current password is wrong", Code.PermissionDenied);
    });
    const { user } = setup({ changePassword });

    await fillPasswordForm(user, "bad-current", "new-password-1", "new-password-1");

    expect(await screen.findByText("current password is wrong")).toBeInTheDocument();
    expect(screen.getByLabelText("New password")).toHaveValue("new-password-1");
  });
});

describe("Settings: sessions", () => {
  it("lists the sessions and marks this device", async () => {
    setup();
    expect(await screen.findByText("10.0.0.1")).toBeInTheDocument();
    expect(screen.getByText("this device")).toBeInTheDocument();
    const rows = screen.getAllByRole("row");
    // The header and two sessions.
    expect(rows).toHaveLength(3);
  });

  it("cannot revoke the current session", async () => {
    setup();
    const row = (await screen.findByText("10.0.0.1")).closest("tr") as HTMLElement;
    expect(within(row).getByRole("button", { name: "Revoke" })).toBeDisabled();
  });

  it("revokes another session and reloads the list", async () => {
    const revokeSession = vi.fn(() => ({}));
    const { user, listSessions } = setup({ revokeSession });
    const row = (await screen.findByText("10.0.0.2")).closest("tr") as HTMLElement;
    const before = listSessions.mock.calls.length;

    await user.click(within(row).getByRole("button", { name: "Revoke" }));

    await waitFor(() => expect(revokeSession).toHaveBeenCalledTimes(1));
    expect(firstArg(revokeSession)).toMatchObject({ id: "s2" });
    expect(await screen.findByText("Session revoked.")).toBeInTheDocument();
    await waitFor(() => expect(listSessions.mock.calls.length).toBeGreaterThan(before));
  });

  it("revokes all other sessions", async () => {
    const revokeOtherSessions = vi.fn(() => ({ revokedSessions: 1n }));
    const { user } = setup({ revokeOtherSessions });
    await screen.findByText("10.0.0.2");

    await user.click(screen.getByRole("button", { name: "Revoke all others" }));

    expect(await screen.findByText("1 other session(s) revoked.")).toBeInTheDocument();
    expect(revokeOtherSessions).toHaveBeenCalledTimes(1);
  });

  it("disables 'Revoke all others' when only this device is logged in", async () => {
    setup({}, [sessions[0]!]);
    await screen.findByText("10.0.0.1");
    expect(screen.getByRole("button", { name: "Revoke all others" })).toBeDisabled();
  });

  it("shows the error when a revoke fails", async () => {
    const revokeSession = vi.fn(() => {
      throw new ConnectError("session not found", Code.NotFound);
    });
    const { user } = setup({ revokeSession });
    const row = (await screen.findByText("10.0.0.2")).closest("tr") as HTMLElement;
    await user.click(within(row).getByRole("button", { name: "Revoke" }));
    expect(await screen.findByText("session not found")).toBeInTheDocument();
  });

  it("shows an error when the list cannot be loaded", async () => {
    installBackend((r) =>
      r.service(AuthService, {
        listSessions: () => {
          throw new ConnectError("db down", Code.Internal);
        },
      }),
    );
    renderAt(<Settings />, { route: "/settings" });
    expect(await screen.findByText("db down")).toBeInTheDocument();
  });
});
