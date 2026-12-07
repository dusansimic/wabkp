import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { AccountBanners } from "@/components/account-banners";
import { AccountService, AccountStatus } from "@/gen/wabkp/v1/account_pb";
import { CLIENT_OUTDATED } from "@/lib/account";
import { installBackend } from "@/test/backend";
import { renderAt } from "@/test/render";

function setup(accounts: Record<string, unknown>[]) {
  const listAccounts = vi.fn(() => ({ accounts }));
  installBackend((r) => r.service(AccountService, { listAccounts } as never));
  return { listAccounts, ...renderAt(<AccountBanners />) };
}

describe("AccountBanners", () => {
  it("shows nothing when all accounts are fine", async () => {
    const { listAccounts } = setup([
      { id: 1n, jid: "49151@s.whatsapp.net", status: AccountStatus.CONNECTED },
    ]);
    await waitFor(() => expect(listAccounts).toHaveBeenCalled());
    // Give React the time to render the answer.
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.queryByTestId("account-banners")).not.toBeInTheDocument();
  });

  it("shows the update banner when WhatsApp rejects the client version", async () => {
    setup([
      {
        id: 1n,
        jid: "49151@s.whatsapp.net",
        pushName: "Ann",
        status: AccountStatus.DISCONNECTED,
        statusDetail: CLIENT_OUTDATED,
      },
    ]);
    const banner = await screen.findByTestId("banner-client_outdated");
    expect(banner).toHaveTextContent("Update wabkp");
    expect(banner).toHaveTextContent("Ann");
    expect(within(banner).getByRole("link", { name: "Open accounts" })).toHaveAttribute(
      "href",
      "/accounts",
    );
  });

  it("shows the ban banner with the end date", async () => {
    const until = new Date(2030, 0, 15, 12, 0, 0);
    setup([
      {
        id: 2n,
        jid: "49152@s.whatsapp.net",
        pushName: "Ben",
        status: AccountStatus.BANNED,
        bannedUntil: timestampFromDate(until),
      },
    ]);
    const banner = await screen.findByTestId("banner-banned");
    expect(banner).toHaveTextContent("Account banned");
    expect(banner).toHaveTextContent(`until ${until.toLocaleString()}`);
    expect(banner).toHaveTextContent("paused");
  });

  it("shows the unlinked banner and one banner for each problem account", async () => {
    setup([
      { id: 3n, jid: "49153@s.whatsapp.net", pushName: "Cy", status: AccountStatus.UNLINKED },
      { id: 4n, jid: "49154@s.whatsapp.net", pushName: "Di", status: AccountStatus.BANNED },
      { id: 5n, jid: "49155@s.whatsapp.net", status: AccountStatus.CONNECTED },
    ]);
    expect(await screen.findByTestId("banner-unlinked")).toHaveTextContent("Cy");
    expect(screen.getByTestId("banner-banned")).toHaveTextContent("Di");
    expect(within(screen.getByTestId("account-banners")).getAllByRole("alert")).toHaveLength(2);
  });
});
