import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import {
  AccountService,
  AccountStatus,
  type StartPairingResponse,
} from "@/gen/wabkp/v1/account_pb";
import { LinkAccount } from "@/routes/link-account";
import { installBackend } from "@/test/backend";
import { renderAt } from "@/test/render";
import { Feed } from "@/test/stream";

type Event = StartPairingResponse["event"];

function setup(requestPairCode = vi.fn(() => ({ code: "ABCD-EFGH" }))) {
  const feed = new Feed<{ event: Event }>();
  installBackend((r) =>
    r.service(AccountService, {
      startPairing: () => feed.iterate(),
      requestPairCode,
    }),
  );
  const view = renderAt(<LinkAccount />, { route: "/accounts/new" });
  const send = (event: Event) => feed.push({ event });
  return { feed, send, requestPairCode, ...view };
}

describe("LinkAccount", () => {
  it("connects, then shows the QR code", async () => {
    const { send } = setup();
    expect(await screen.findByText("Connecting to WhatsApp...")).toBeInTheDocument();
    expect(screen.queryByTestId("qr-code")).not.toBeInTheDocument();

    send({ case: "started", value: { pairingId: "p1" } as never });
    send({ case: "qrCode", value: { code: "2@qr-code-data", expiresInSeconds: 20 } as never });

    expect(await screen.findByTestId("qr-code")).toBeInTheDocument();
    expect(screen.getByText(/A new code comes in \d+ s/)).toBeInTheDocument();
  });

  it("opens only one stream", async () => {
    const { feed } = setup();
    await screen.findByText("Connecting to WhatsApp...");
    expect(feed.opened).toBe(1);
  });

  it("validates the phone number and shows the pair code from the server", async () => {
    const { send, user, requestPairCode } = setup();
    send({ case: "started", value: { pairingId: "p1" } as never });
    await user.click(await screen.findByRole("tab", { name: "Phone number" }));

    const button = screen.getByRole("button", { name: "Get pair code" });
    await waitFor(() => expect(button).toBeEnabled());

    await user.type(screen.getByLabelText(/Phone number of the WhatsApp account/), "0151123");
    await user.click(button);
    expect(await screen.findByText(/Start with the country code/)).toBeInTheDocument();
    expect(requestPairCode).not.toHaveBeenCalled();

    await user.clear(screen.getByLabelText(/Phone number of the WhatsApp account/));
    await user.type(
      screen.getByLabelText(/Phone number of the WhatsApp account/),
      "+49 151 1234 5678",
    );
    await user.click(button);

    expect(await screen.findByTestId("pair-code")).toHaveTextContent("ABCD-EFGH");
    expect(requestPairCode).toHaveBeenCalledWith(
      expect.objectContaining({ pairingId: "p1", phone: "+49 151 1234 5678" }),
      expect.anything(),
    );
  });

  it("shows an error toast when the pair code request fails", async () => {
    const { send, user } = setup(
      vi.fn(() => {
        throw new ConnectError("rate limited", Code.ResourceExhausted);
      }),
    );
    send({ case: "started", value: { pairingId: "p1" } as never });
    await user.click(await screen.findByRole("tab", { name: "Phone number" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Get pair code" })).toBeEnabled(),
    );
    await user.type(screen.getByLabelText(/Phone number of the WhatsApp account/), "+491511234567");
    await user.click(screen.getByRole("button", { name: "Get pair code" }));

    expect(await screen.findByText("rate limited")).toBeInTheDocument();
    expect(screen.queryByTestId("pair-code")).not.toBeInTheDocument();
  });

  it("shows success with a link to the chats and reloads the account list", async () => {
    const { send } = setup();
    send({ case: "started", value: { pairingId: "p1" } as never });
    send({
      case: "paired",
      value: {
        account: {
          id: 7n,
          jid: "491511234567:12@s.whatsapp.net",
          pushName: "Ann",
          status: AccountStatus.CONNECTED,
        },
      } as never,
    });

    expect(await screen.findByText("Account linked")).toBeInTheDocument();
    expect(screen.getByText(/Ann \(\+491511234567\) is linked/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Go to chats" })).toHaveAttribute(
      "href",
      "/accounts/7/chats",
    );
    expect(screen.getByRole("link", { name: "All accounts" })).toHaveAttribute("href", "/accounts");
  });

  it("shows the expired state and starts again on retry", async () => {
    const { send, user, feed } = setup();
    send({ case: "started", value: { pairingId: "p1" } as never });
    send({ case: "expired", value: {} as never });

    expect(await screen.findByText("The codes expired")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(feed.opened).toBe(2));
    expect(await screen.findByText("Connecting to WhatsApp...")).toBeInTheDocument();
  });

  it("shows the reason when WhatsApp wants something that is not supported", async () => {
    const { send } = setup();
    send({ case: "unsupported", value: { reason: "Passkeys are not supported" } as never });

    expect(await screen.findByText("Not supported")).toBeInTheDocument();
    expect(screen.getByText("Passkeys are not supported")).toBeInTheDocument();
  });

  it("shows the error from the stream", async () => {
    const { send } = setup();
    send({ case: "error", value: { message: "pairing was rejected" } as never });

    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText("Linking failed")).toBeInTheDocument();
    expect(within(alert).getByText("pairing was rejected")).toBeInTheDocument();
  });

  it("shows an error when the stream breaks", async () => {
    const { feed } = setup();
    await screen.findByText("Connecting to WhatsApp...");
    feed.fail(new ConnectError("backend restarted", Code.Unavailable));

    expect(await screen.findByText("Linking failed")).toBeInTheDocument();
    expect(screen.getByText(/backend restarted/)).toBeInTheDocument();
  });
});
