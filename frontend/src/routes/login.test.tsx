import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { appRoutes } from "@/app-routes";
import { AuthService } from "@/gen/wabkp/v1/auth_pb";
import { Login } from "@/routes/login";
import { installBackend } from "@/test/backend";
import { renderAt, renderRoutes, where } from "@/test/render";

describe("Login", () => {
  it("shows validation errors and does not call the server for empty fields", async () => {
    const login = vi.fn(() => ({}));
    installBackend((r) => r.service(AuthService, { login }));
    const { user } = renderAt(<Login />, { route: "/login" });

    await user.click(screen.getByRole("button", { name: "Log in" }));

    expect(await screen.findByText("Enter your username")).toBeInTheDocument();
    expect(screen.getByText("Enter your password")).toBeInTheDocument();
    expect(login).not.toHaveBeenCalled();
  });

  it("shows the server error for a wrong password and stays on the page", async () => {
    installBackend((r) =>
      r.service(AuthService, {
        login: () => {
          throw new ConnectError("invalid username or password", Code.Unauthenticated);
        },
      }),
    );
    const { user, router } = renderAt(<Login />, { route: "/login" });

    await user.type(screen.getByLabelText("Username"), "admin");
    await user.type(screen.getByLabelText("Password"), "wrong");
    await user.click(screen.getByRole("button", { name: "Log in" }));

    expect(await screen.findByText("invalid username or password")).toBeInTheDocument();
    expect(where(router)).toBe("/login");
  });

  it("sends the credentials and goes to the home page", async () => {
    const login = vi.fn(() => ({}));
    installBackend((r) => r.service(AuthService, { login }));
    const { user, router } = renderAt(<Login />, { route: "/login" });

    await user.type(screen.getByLabelText("Username"), "admin");
    await user.type(screen.getByLabelText("Password"), "s3cret-pass");
    await user.click(screen.getByRole("button", { name: "Log in" }));

    await waitFor(() => expect(where(router)).toBe("/"));
    expect(login).toHaveBeenCalledTimes(1);
    const req = (login.mock.calls[0] as unknown as [{ username: string; password: string }])[0];
    expect(req).toMatchObject({ username: "admin", password: "s3cret-pass" });
  });

  it("goes back to the page from the next parameter", async () => {
    installBackend((r) => r.service(AuthService, { login: () => ({}) }));
    const { user, router } = renderAt(<Login />, { route: "/login", path: "/login?next=%2Fjobs" });

    await user.type(screen.getByLabelText("Username"), "admin");
    await user.type(screen.getByLabelText("Password"), "pw");
    await user.click(screen.getByRole("button", { name: "Log in" }));

    await waitFor(() => expect(where(router)).toBe("/jobs"));
  });

  it("ignores an external next parameter (open redirect)", async () => {
    installBackend((r) => r.service(AuthService, { login: () => ({}) }));
    const { user, router } = renderAt(<Login />, {
      route: "/login",
      path: "/login?next=%2F%2Fevil.example",
    });

    await user.type(screen.getByLabelText("Username"), "admin");
    await user.type(screen.getByLabelText("Password"), "pw");
    await user.click(screen.getByRole("button", { name: "Log in" }));

    await waitFor(() => expect(where(router)).toBe("/"));
  });
});

describe("route auth guard", () => {
  it("sends a visitor without a session to the login page and keeps the target", async () => {
    installBackend((r) =>
      r.service(AuthService, {
        getMe: () => {
          throw new ConnectError("not authenticated", Code.Unauthenticated);
        },
      }),
    );
    const { router } = renderRoutes(appRoutes, "/jobs?x=1");

    await waitFor(() => expect(where(router)).toBe("/login?next=%2Fjobs%3Fx%3D1"));
    expect(await screen.findByRole("button", { name: "Log in" })).toBeInTheDocument();
  });

  it("sends a visitor with a session away from the login page", async () => {
    installBackend((r) =>
      r.service(AuthService, { getMe: () => ({ user: { id: 1n, username: "admin" } }) }),
    );
    const { router } = renderRoutes(appRoutes, "/login?next=%2Fsettings");

    await waitFor(() => expect(where(router)).toBe("/settings"));
  });

  it("shows an error page when the session check fails for another reason", async () => {
    installBackend((r) =>
      r.service(AuthService, {
        getMe: () => {
          throw new ConnectError("database down", Code.Internal);
        },
      }),
    );
    const { router } = renderRoutes(appRoutes, "/jobs");

    // No redirect to login: the user may still have a valid session.
    vi.spyOn(console, "error").mockImplementation(() => {});
    expect(
      await screen.findByRole("heading", { name: /unexpected application error/i }),
    ).toBeInTheDocument();
    expect(where(router)).toBe("/jobs");
  });
});
