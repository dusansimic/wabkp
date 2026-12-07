import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { AccountService, AccountStatus } from "@/gen/wabkp/v1/account_pb";
import { BackupService, ContentKind, JobMode, JobState } from "@/gen/wabkp/v1/backup_pb";
import { ChatKind, ChatService } from "@/gen/wabkp/v1/chat_pb";
import { Chats } from "@/routes/chats";
import { useChatSelection } from "@/stores/chat-selection";
import { installBackend } from "@/test/backend";
import { renderRoutes, where } from "@/test/render";

const account = {
  id: 1n,
  jid: "491511234567:3@s.whatsapp.net",
  pushName: "Me",
  status: AccountStatus.CONNECTED,
  historyProgress: 100,
};

const chats = [
  { id: 10n, accountId: 1n, jid: "4915100001@s.whatsapp.net", kind: ChatKind.DM, name: "Ann" },
  { id: 11n, accountId: 1n, jid: "4915100002@s.whatsapp.net", kind: ChatKind.DM, name: "Ben" },
  {
    id: 12n,
    accountId: 1n,
    jid: "123@g.us",
    kind: ChatKind.GROUP,
    name: "Family",
    jobState: JobState.LIVE,
    jobMode: "continuous",
  },
];

function setup(
  opts: { listChats?: ReturnType<typeof vi.fn>; createJobs?: ReturnType<typeof vi.fn> } = {},
) {
  const listChats = opts.listChats ?? vi.fn(() => ({ chats }));
  const createJobs = opts.createJobs ?? vi.fn(() => ({ jobs: [] }));
  installBackend((r) => {
    r.service(AccountService, { listAccounts: () => ({ accounts: [account] }) });
    r.service(ChatService, { listChats } as never);
    r.service(BackupService, { createJobs } as never);
  });
  const view = renderRoutes(
    [
      { path: "/accounts/:id/chats", element: <Chats /> },
      { path: "/jobs", element: <div>jobs page</div> },
    ],
    "/accounts/1/chats",
  );
  return { listChats, createJobs, ...view };
}

describe("Chats page", () => {
  beforeEach(() => {
    useChatSelection.setState({ accountId: undefined, selected: new Set() });
  });

  it("lists the chats with the job state", async () => {
    setup();
    expect(await screen.findByText("Ann")).toBeInTheDocument();
    expect(screen.getAllByTestId("chat-row")).toHaveLength(3);
    const family = screen.getByText("Family").closest("tr") as HTMLElement;
    expect(within(family).getByTestId("chat-job-state")).toHaveTextContent("Live");
    expect(screen.queryByTestId("selection-bar")).not.toBeInTheDocument();
  });

  it("shows an empty state and an error state", async () => {
    setup({ listChats: vi.fn(() => ({ chats: [] })) });
    expect(await screen.findByTestId("no-chats")).toHaveTextContent("No chats yet.");
  });

  it("shows the error when the chat list cannot be loaded", async () => {
    setup({
      listChats: vi.fn(() => {
        throw new ConnectError("boom", Code.Internal);
      }),
    });
    expect(await screen.findByText(/Cannot load chats/)).toBeInTheDocument();
  });

  it("selects chats, shows the count and clears the selection", async () => {
    const { user } = setup();
    await screen.findByText("Ann");

    await user.click(screen.getByRole("checkbox", { name: "Select Ann" }));
    await user.click(screen.getByRole("checkbox", { name: "Select Ben" }));
    const bar = screen.getByTestId("selection-bar");
    expect(within(bar).getByText("2 selected")).toBeInTheDocument();
    expect(within(bar).getByRole("button", { name: "Back up 2 chats" })).toBeInTheDocument();

    await user.click(screen.getByRole("checkbox", { name: "Select Ann" }));
    expect(within(bar).getByRole("button", { name: "Back up 1 chat" })).toBeInTheDocument();

    await user.click(within(bar).getByRole("button", { name: "Clear" }));
    expect(screen.queryByTestId("selection-bar")).not.toBeInTheDocument();
  });

  it("selects all loaded chats with the header checkbox", async () => {
    const { user } = setup();
    await screen.findByText("Ann");
    await user.click(screen.getByRole("checkbox", { name: "Select all loaded chats" }));
    expect(within(screen.getByTestId("selection-bar")).getByText("3 selected")).toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Select all loaded chats" }));
    expect(screen.queryByTestId("selection-bar")).not.toBeInTheDocument();
  });

  it("starts a snapshot backup with the chosen content and goes to the jobs page", async () => {
    const { user, createJobs, router } = setup();
    await screen.findByText("Ann");
    await user.click(screen.getByRole("checkbox", { name: "Select Ann" }));
    await user.click(screen.getByRole("checkbox", { name: "Select Ben" }));
    await user.click(screen.getByRole("button", { name: "Back up 2 chats" }));

    const dialog = await screen.findByRole("dialog", { name: "Back up 2 chats" });
    await user.click(within(dialog).getByRole("radio", { name: /Snapshot/ }));
    await user.click(within(dialog).getByRole("checkbox", { name: "Photos" }));
    await user.click(within(dialog).getByRole("checkbox", { name: "Stickers" }));
    await user.click(within(dialog).getByRole("button", { name: "Start backup" }));

    await waitFor(() => expect(createJobs).toHaveBeenCalledTimes(1));
    const [req] = createJobs.mock.calls[0] as unknown as [
      { chatIds: bigint[]; config: { mode: JobMode; kinds: ContentKind[]; fetchOlder: boolean } },
    ];
    expect(req.chatIds.sort()).toEqual([10n, 11n]);
    expect(req.config.mode).toBe(JobMode.SNAPSHOT);
    expect(req.config.kinds).toEqual([
      ContentKind.TEXT,
      ContentKind.VIDEOS,
      ContentKind.VIDEO_NOTES,
      ContentKind.VOICE_NOTES,
      ContentKind.AUDIO_FILES,
      ContentKind.DOCUMENTS,
      ContentKind.STICKERS,
    ]);
    expect(req.config.fetchOlder).toBe(false);

    await waitFor(() => expect(where(router)).toBe("/jobs"));
    expect(useChatSelection.getState().selected.size).toBe(0);
  });

  it("keeps the dialog open and shows the server error when a job exists", async () => {
    const { user } = setup({
      createJobs: vi.fn(() => {
        throw new ConnectError("chat Ann already has a backup job", Code.AlreadyExists);
      }),
    });
    await screen.findByText("Ann");
    await user.click(screen.getByRole("checkbox", { name: "Select Ann" }));
    await user.click(screen.getByRole("button", { name: "Back up 1 chat" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Start backup" }));

    expect(await screen.findByText("chat Ann already has a backup job")).toBeInTheDocument();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(useChatSelection.getState().selected.size).toBe(1);
  });

  it("sends the filters to the server", async () => {
    const { user, listChats } = setup();
    await screen.findByText("Ann");

    await user.type(screen.getByRole("textbox", { name: "Search chats" }), "fam");
    await waitFor(() => {
      const last = listChats.mock.calls.at(-1) as unknown as [{ search: string }];
      expect(last[0].search).toBe("fam");
    });

    await user.click(screen.getByRole("switch", { name: "Archived chats" }));
    await waitFor(() => {
      const last = listChats.mock.calls.at(-1) as unknown as [{ archived?: boolean }];
      expect(last[0].archived).toBe(false);
    });
  });

  it("shows an error for an invalid account id", () => {
    installBackend(() => {});
    renderRoutes([{ path: "/accounts/:id/chats", element: <Chats /> }], "/accounts/abc/chats");
    expect(screen.getByText("Invalid account.")).toBeInTheDocument();
  });
});
