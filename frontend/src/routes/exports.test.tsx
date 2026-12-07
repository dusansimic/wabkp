import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { AccountService, AccountStatus } from "@/gen/wabkp/v1/account_pb";
import { ContentKind } from "@/gen/wabkp/v1/backup_pb";
import { ChatKind, ChatService } from "@/gen/wabkp/v1/chat_pb";
import { ExportFormat, ExportService, ExportState } from "@/gen/wabkp/v1/export_pb";
import { Exports } from "@/routes/exports";
import { installBackend } from "@/test/backend";
import { renderRoutes, where } from "@/test/render";

function firstArg(fn: ReturnType<typeof vi.fn>): Record<string, unknown> {
  return (fn.mock.calls[0] as unknown[])[0] as Record<string, unknown>;
}

const exp = (over: Record<string, unknown> = {}) => ({
  id: 5n,
  chats: [{ id: 10n, name: "Ann" }],
  formats: [ExportFormat.HTML, ExportFormat.JSON],
  state: ExportState.DONE,
  sizeBytes: 2048n,
  chatsDone: 1,
  messagesWritten: 1200n,
  mediaWritten: 30n,
  createdAt: timestampFromDate(new Date(Date.now() - 3_600_000)),
  downloadPath: "/files/exports/5",
  ...over,
});

const account = {
  id: 1n,
  jid: "491511234567:3@s.whatsapp.net",
  pushName: "Me",
  status: AccountStatus.CONNECTED,
};
const chats = [
  { id: 10n, accountId: 1n, kind: ChatKind.DM, name: "Ann", jobState: 5 },
  { id: 11n, accountId: 1n, kind: ChatKind.GROUP, name: "Family", jobState: 5 },
];

function setup(
  opts: {
    exports?: unknown[];
    createExport?: ReturnType<typeof vi.fn>;
    deleteExport?: ReturnType<typeof vi.fn>;
  } = {},
) {
  const listExports = vi.fn(() => ({ exports: opts.exports ?? [] }));
  const createExport =
    opts.createExport ?? vi.fn(() => ({ export: exp({ state: ExportState.QUEUED }) }));
  const deleteExport = opts.deleteExport ?? vi.fn(() => ({}));
  const listChats = vi.fn(() => ({ chats }));
  installBackend((r) => {
    r.service(ExportService, { listExports, createExport, deleteExport } as never);
    r.service(AccountService, { listAccounts: () => ({ accounts: [account] }) });
    r.service(ChatService, { listChats });
  });
  const view = renderRoutes([{ path: "/exports", element: <Exports /> }], "/exports");
  return { listExports, createExport, deleteExport, listChats, ...view };
}

describe("Exports page", () => {
  it("shows the empty state", async () => {
    setup();
    expect(await screen.findByTestId("no-exports")).toBeInTheDocument();
  });

  it("lists a finished export with a download link", async () => {
    setup({ exports: [exp()] });
    const row = await screen.findByTestId("export-row");
    expect(within(row).getByText("Ann")).toBeInTheDocument();
    expect(within(row).getByText("HTML")).toBeInTheDocument();
    expect(within(row).getByText("JSON")).toBeInTheDocument();
    expect(within(row).getByTestId("export-state")).toHaveTextContent("Done");
    expect(within(row).getByTestId("export-download")).toHaveAttribute("href", "/files/exports/5");
    expect(row).toHaveTextContent("1,200 messages");
    expect(row).toHaveTextContent("2.0 KB");
  });

  it("shows progress for a running export and no download link", async () => {
    setup({
      exports: [
        exp({
          state: ExportState.RUNNING,
          chats: [
            { id: 10n, name: "Ann" },
            { id: 11n, name: "Ben" },
          ],
          chatsDone: 1,
          downloadPath: "",
        }),
      ],
    });
    const row = await screen.findByTestId("export-row");
    expect(within(row).getByTestId("export-state")).toHaveTextContent("Running");
    expect(within(row).getByLabelText("Export progress")).toBeInTheDocument();
    expect(row).toHaveTextContent("1/2 chats");
    expect(within(row).queryByTestId("export-download")).not.toBeInTheDocument();
  });

  it("shows the error of a failed export", async () => {
    setup({
      exports: [exp({ state: ExportState.FAILED, error: "segment gone", downloadPath: "" })],
    });
    const row = await screen.findByTestId("export-row");
    expect(within(row).getByTestId("export-state")).toHaveTextContent("Failed");
    expect(within(row).getByText("segment gone")).toBeInTheDocument();
  });

  it("deletes an export after the confirmation", async () => {
    const { user, deleteExport } = setup({ exports: [exp()] });
    await user.click(await screen.findByRole("button", { name: "Delete export" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(deleteExport).toHaveBeenCalledTimes(1));
    expect(firstArg(deleteExport)).toMatchObject({ id: 5n });
    expect(await screen.findByText("Export deleted")).toBeInTheDocument();
  });

  it("warns that deleting a running export stops it", async () => {
    const { user } = setup({ exports: [exp({ state: ExportState.RUNNING, downloadPath: "" })] });
    await user.click(await screen.findByRole("button", { name: "Delete export" }));
    expect(await screen.findByText(/still running/)).toBeInTheDocument();
  });
});

describe("Export dialog", () => {
  async function openDialog(opts: Parameters<typeof setup>[0] = {}) {
    const ctx = setup(opts);
    await ctx.user.click(await screen.findByRole("button", { name: "New export" }));
    const dialog = await screen.findByRole("dialog", { name: "New export" });
    return { ...ctx, dialog };
  }

  it("needs a chat before it can start", async () => {
    const { dialog } = await openDialog();
    expect(within(dialog).getByText("Select at least one chat")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Start export" })).toBeDisabled();
  });

  it("needs at least one format", async () => {
    const { dialog, user } = await openDialog();
    await user.click(await within(dialog).findByRole("checkbox", { name: "Ann" }));
    expect(within(dialog).getByRole("button", { name: "Start export" })).toBeEnabled();
    // HTML is on by default. Turn it off.
    await user.click(within(dialog).getByRole("checkbox", { name: /^HTML/ }));
    expect(within(dialog).getByText("Select at least one format")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Start export" })).toBeDisabled();
  });

  it("sends the chosen chats, formats and content", async () => {
    const { dialog, user, createExport, router } = await openDialog();

    await user.click(await within(dialog).findByRole("checkbox", { name: "Ann" }));
    await user.click(within(dialog).getByRole("checkbox", { name: "Family" }));
    await user.click(within(dialog).getByRole("checkbox", { name: /^JSON/ }));
    await user.click(within(dialog).getByRole("checkbox", { name: /^TXT/ }));
    await user.click(within(dialog).getByRole("checkbox", { name: "Stickers" }));
    expect(within(dialog).getByText("2 selected")).toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Start export" }));

    await waitFor(() => expect(createExport).toHaveBeenCalledTimes(1));
    const req = firstArg(createExport) as {
      chatIds: bigint[];
      formats: ExportFormat[];
      kinds: ContentKind[];
      timeZone: string;
      from?: unknown;
      to?: unknown;
    };
    expect(req.chatIds).toEqual([10n, 11n]);
    expect(req.formats).toEqual([ExportFormat.HTML, ExportFormat.JSON, ExportFormat.TXT]);
    // Stickers were turned off. Text is locked on. Profile pictures are not offered.
    expect(req.kinds).toContain(ContentKind.TEXT);
    expect(req.kinds).not.toContain(ContentKind.STICKERS);
    expect(req.kinds).not.toContain(ContentKind.PROFILE_PICTURES);
    expect(req.timeZone).toBe(Intl.DateTimeFormat().resolvedOptions().timeZone);
    expect(req.from).toBeUndefined();
    expect(req.to).toBeUndefined();
    expect(await screen.findByText(/Export queued/)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(where(router)).toBe("/exports");
  });

  it("selects all shown chats at once", async () => {
    const { dialog, user, createExport } = await openDialog();
    await user.click(await within(dialog).findByRole("checkbox", { name: "Select all shown" }));
    expect(within(dialog).getByText("2 selected")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Start export" }));
    await waitFor(() => expect(createExport).toHaveBeenCalled());
    expect(firstArg(createExport).chatIds).toEqual([10n, 11n]);
  });

  it("only lists chats that have a backup job", async () => {
    const { listChats } = await openDialog();
    await waitFor(() => expect(listChats).toHaveBeenCalled());
    expect(firstArg(listChats)).toMatchObject({ accountId: 1n, hasJob: true });
  });

  it("shows the server error and keeps the dialog open", async () => {
    const createExport = vi.fn(() => {
      throw new ConnectError("chat has no stored data", Code.FailedPrecondition);
    });
    const { dialog, user } = await openDialog({ createExport });
    await user.click(await within(dialog).findByRole("checkbox", { name: "Ann" }));
    await user.click(within(dialog).getByRole("button", { name: "Start export" }));
    expect(await screen.findByText("chat has no stored data")).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "New export" })).toBeInTheDocument();
  });
});
