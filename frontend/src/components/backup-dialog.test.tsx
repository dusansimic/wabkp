import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { render } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { BackupDialog } from "@/components/backup-dialog";
import { defaultFormValues } from "@/lib/jobs";

function setup(overrides: Partial<Parameters<typeof BackupDialog>[0]> = {}) {
  const onSubmit = vi.fn(async () => {});
  const onOpenChange = vi.fn();
  const user = userEvent.setup();
  render(
    <BackupDialog
      open
      onOpenChange={onOpenChange}
      title="Back up 2 chats"
      submitLabel="Start backup"
      initial={defaultFormValues()}
      onSubmit={onSubmit}
      {...overrides}
    />,
  );
  return { onSubmit, onOpenChange, user };
}

describe("BackupDialog", () => {
  it("has the default checklist: text locked on, stickers and profile pictures off", () => {
    setup();
    const box = (name: RegExp | string) => screen.getByRole("checkbox", { name });
    expect(box(/^Messages/)).toBeChecked();
    expect(box(/^Messages/)).toBeDisabled();
    expect(box("Photos")).toBeChecked();
    expect(box(/^Videos/)).toBeChecked();
    expect(box("Documents")).toBeChecked();
    expect(box("Stickers")).not.toBeChecked();
    expect(box(/^Profile pictures/)).not.toBeChecked();
    expect(screen.getByRole("radio", { name: /Continuous/ })).toBeChecked();
  });

  it("submits the chosen mode, kinds and options", async () => {
    const { onSubmit, user } = setup();

    await user.click(screen.getByRole("radio", { name: /Snapshot/ }));
    await user.click(screen.getByRole("checkbox", { name: "Photos" }));
    await user.click(screen.getByRole("checkbox", { name: "Stickers" }));
    await user.click(screen.getByRole("switch", { name: /Fetch older history/ }));
    expect(screen.getByText(/This is slow/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Start backup" }));

    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    const [values] = onSubmit.mock.calls[0] as unknown as [ReturnType<typeof defaultFormValues>];
    expect(values.mode).toBe("snapshot");
    expect(values.fetchOlder).toBe(true);
    // 1 = text, 3 = videos, 7 = stickers in the proto. Photos (2) is off.
    expect(values.kinds).toContain(1);
    expect(values.kinds).toContain(7);
    expect(values.kinds).not.toContain(2);
    expect(values.from).toBeUndefined();
  });

  it("blocks the submit when the end date is before the start date", async () => {
    const { onSubmit, user } = setup({
      initial: { ...defaultFormValues(), from: new Date(2024, 5, 10), to: new Date(2024, 5, 1) },
    });

    expect(screen.getByRole("alert")).toHaveTextContent("The end date is before the start date");
    const submit = screen.getByRole("button", { name: "Start backup" });
    expect(submit).toBeDisabled();
    await user.click(submit);
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it("accepts a range with the same start and end day", () => {
    setup({
      initial: { ...defaultFormValues(), from: new Date(2024, 5, 10), to: new Date(2024, 5, 10) },
    });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start backup" })).toBeEnabled();
  });

  it("clears a date with the clear button", async () => {
    const { user } = setup({ initial: { ...defaultFormValues(), from: new Date(2024, 0, 15) } });
    expect(screen.getByRole("button", { name: "From date" })).toHaveTextContent("From: 2024-01-15");
    await user.click(screen.getByRole("button", { name: "Clear From date" }));
    expect(screen.getByRole("button", { name: "From date" })).toHaveTextContent("From: any");
  });

  it("closes after a good submit and stays open after a failed one", async () => {
    const ok = setup();
    await ok.user.click(screen.getByRole("button", { name: "Start backup" }));
    await waitFor(() => expect(ok.onOpenChange).toHaveBeenCalledWith(false));
  });

  it("stays open when the submit throws", async () => {
    const onSubmit = vi.fn(async () => {
      throw new Error("chat already has a job");
    });
    const { onOpenChange, user } = setup({ onSubmit });
    await user.click(screen.getByRole("button", { name: "Start backup" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalled());
    expect(onOpenChange).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Start backup" })).toBeEnabled();
  });

  it("cancel closes without a submit", async () => {
    const { onSubmit, onOpenChange, user } = setup();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onOpenChange).toHaveBeenCalledWith(false);
    expect(onSubmit).not.toHaveBeenCalled();
  });
});
