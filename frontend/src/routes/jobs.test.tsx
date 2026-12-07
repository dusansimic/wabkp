import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ChatKind } from "@/gen/wabkp/v1/chat_pb";
import {
  BackupService,
  ContentKind,
  JobMode,
  JobState,
  type WatchProgressResponse,
} from "@/gen/wabkp/v1/backup_pb";
import { Jobs } from "@/routes/jobs";
import { installBackend } from "@/test/backend";
import { renderAt } from "@/test/render";
import { Feed } from "@/test/stream";

/** The request of the first call of a fake handler. */
function firstArg(fn: ReturnType<typeof vi.fn>): unknown {
  return (fn.mock.calls[0] as unknown[])[0];
}

/** The fill of a progress bar in percent. (The shadcn bar has no aria-valuenow.) */
function fill(bar: HTMLElement): number {
  const ind = bar.querySelector<HTMLElement>("[data-slot=progress-indicator]");
  const m = /translateX\(-?([\d.]+)%\)/.exec(ind?.style.transform ?? "");
  return 100 - Number(m?.[1] ?? NaN);
}

type Row = WatchProgressResponse["jobs"][number];

const config = (mode: JobMode) => ({
  mode,
  kinds: [ContentKind.TEXT, ContentKind.PHOTOS],
  fetchOlder: false,
});

function job(over: Record<string, unknown> = {}, progress?: Record<string, unknown>): Row {
  return {
    job: {
      id: 1n,
      chatId: 10n,
      chatName: "Ann",
      chatKind: ChatKind.DM,
      accountId: 1n,
      accountName: "Me",
      accountStatus: "connected",
      config: config(JobMode.SNAPSHOT),
      state: JobState.MEDIA,
      paused: false,
      ...over,
    },
    progress,
  } as unknown as Row;
}

function setup(extra: Record<string, unknown> = {}) {
  const feed = new Feed<{ jobs: Row[] }>();
  installBackend((r) =>
    r.service(BackupService, {
      watchProgress: () => feed.iterate(),
      ...extra,
    }),
  );
  const view = renderAt(<Jobs />, { route: "/jobs" });
  return { feed, ...view };
}

describe("Jobs page", () => {
  it("shows a skeleton, then the empty state", async () => {
    const { feed } = setup();
    expect(screen.queryByTestId("no-jobs")).not.toBeInTheDocument();
    feed.push({ jobs: [] });
    expect(await screen.findByTestId("no-jobs")).toBeInTheDocument();
  });

  it("renders state, message progress and media progress", async () => {
    const { feed } = setup();
    feed.push({
      jobs: [
        job(
          {},
          {
            sealedMessages: 90n,
            stagedMessages: 10n,
            mediaBytes: 3n * 1024n * 1024n,
            media: { pending: 5n, stored: 10n, failed: 2n, unavailable: 3n },
          },
        ),
      ],
    });

    const row = await screen.findByTestId("job-row");
    expect(within(row).getByText("Ann")).toBeInTheDocument();
    expect(within(row).getByText("Snapshot")).toBeInTheDocument();
    expect(within(row).getByTestId("job-state")).toHaveTextContent("Media");
    expect(within(row).getByText("100")).toBeInTheDocument(); // 90 sealed + 10 staged
    expect(fill(within(row).getByLabelText("Messages sealed"))).toBe(90);
    // 10 stored + 2 failed + 3 gone of 20 files = 75 %
    expect(fill(within(row).getByLabelText("Media done"))).toBe(75);
    expect(row).toHaveTextContent("10 stored, 5 pending, 2 failed, 3 gone");
    expect(row).toHaveTextContent("3.0 MB");
  });

  it("updates the row when the server pushes new numbers", async () => {
    const { feed } = setup();
    feed.push({ jobs: [job({}, { sealedMessages: 0n, stagedMessages: 10n })] });
    expect(fill(await screen.findByLabelText("Messages sealed"))).toBe(0);

    feed.push({
      jobs: [job({ state: JobState.DONE }, { sealedMessages: 10n, stagedMessages: 0n })],
    });
    await waitFor(() => expect(fill(screen.getByLabelText("Messages sealed"))).toBe(100));
    expect(screen.getByTestId("job-state")).toHaveTextContent("Done");
  });

  it("shows paused jobs and the account note", async () => {
    const { feed } = setup();
    feed.push({
      jobs: [
        job({
          paused: true,
          accountStatus: "banned",
          accountStatusDetail: "temporary",
          state: JobState.LIVE,
        }),
      ],
    });
    expect(await screen.findByTestId("job-state")).toHaveTextContent("Paused");
    expect(screen.getByText("Account: banned (temporary)")).toBeInTheDocument();
  });

  it("shows the connection warning when the stream breaks", async () => {
    const { feed } = setup();
    feed.push({ jobs: [job()] });
    await screen.findByTestId("job-row");
    feed.fail(new ConnectError("gone", Code.Unavailable));
    expect(await screen.findByText(/Connection lost/)).toBeInTheDocument();
    // The old rows stay visible.
    expect(screen.getByTestId("job-row")).toBeInTheDocument();
  });

  it("offers the actions that fit the job and calls the server", async () => {
    const pauseJob = vi.fn(() => ({}));
    const runSnapshotAgain = vi.fn(() => ({}));
    const { feed, user } = setup({ pauseJob, runSnapshotAgain });
    feed.push({
      jobs: [job({ state: JobState.DONE }, { media: { failed: 1n } })],
    });

    await user.click(await screen.findByRole("button", { name: "Job actions" }));
    expect(screen.getByRole("menuitem", { name: "Pause" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Resume" })).not.toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Run again" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Retry failed media" })).toBeInTheDocument();

    await user.click(screen.getByRole("menuitem", { name: "Run again" }));
    await waitFor(() => expect(runSnapshotAgain).toHaveBeenCalledTimes(1));
    expect((runSnapshotAgain.mock.calls[0] as unknown as [{ id: bigint }])[0].id).toBe(1n);
    expect(await screen.findByText("Snapshot started again")).toBeInTheDocument();
  });

  it("a paused continuous job can be resumed but not run again", async () => {
    const { feed, user } = setup();
    feed.push({
      jobs: [job({ paused: true, state: JobState.LIVE, config: config(JobMode.CONTINUOUS) })],
    });
    await user.click(await screen.findByRole("button", { name: "Job actions" }));
    expect(screen.getByRole("menuitem", { name: "Resume" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Pause" })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Run again" })).not.toBeInTheDocument();
  });

  it("deletes a job with the choice to delete the data", async () => {
    const deleteJob = vi.fn(() => ({}));
    const { feed, user } = setup({ deleteJob });
    feed.push({ jobs: [job()] });

    await user.click(await screen.findByRole("button", { name: "Job actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("checkbox", { name: /Also delete the saved data/ }));
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(deleteJob).toHaveBeenCalledTimes(1));
    expect(firstArg(deleteJob)).toMatchObject({ id: 1n, deleteData: true });
  });

  it("deleting without the checkbox keeps the data", async () => {
    const deleteJob = vi.fn(() => ({}));
    const { feed, user } = setup({ deleteJob });
    feed.push({ jobs: [job()] });
    await user.click(await screen.findByRole("button", { name: "Job actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(deleteJob).toHaveBeenCalled());
    expect(firstArg(deleteJob)).toMatchObject({ id: 1n, deleteData: false });
  });

  it("edits a job and sends the new config", async () => {
    const updateJob = vi.fn(() => ({}));
    const { feed, user } = setup({ updateJob });
    feed.push({ jobs: [job({ state: JobState.LIVE })] });

    await user.click(await screen.findByRole("button", { name: "Job actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: /Change job for Ann/ });
    // The form starts with the config of the job: snapshot, text and photos.
    expect(within(dialog).getByRole("radio", { name: /Snapshot/ })).toBeChecked();
    expect(within(dialog).getByRole("checkbox", { name: "Photos" })).toBeChecked();
    expect(within(dialog).getByRole("checkbox", { name: "Documents" })).not.toBeChecked();

    await user.click(within(dialog).getByRole("checkbox", { name: "Documents" }));
    await user.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(updateJob).toHaveBeenCalledTimes(1));
    const [req] = updateJob.mock.calls[0] as unknown as [
      { id: bigint; config: { mode: JobMode; kinds: ContentKind[] } },
    ];
    expect(req.id).toBe(1n);
    expect(req.config.mode).toBe(JobMode.SNAPSHOT);
    expect(req.config.kinds).toEqual([ContentKind.TEXT, ContentKind.PHOTOS, ContentKind.DOCUMENTS]);
  });
});
