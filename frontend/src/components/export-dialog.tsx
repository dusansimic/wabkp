import { ConnectError } from "@connectrpc/connect";
import { createConnectQueryKey, useInfiniteQuery, useMutation } from "@connectrpc/connect-query";
import { useForm } from "@tanstack/react-form";
import { useQueryClient } from "@tanstack/react-query";
import { SearchIcon } from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { DatePick } from "@/components/backup-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { ChatService } from "@/gen/wabkp/v1/chat_pb";
import { ExportFormat, ExportService } from "@/gen/wabkp/v1/export_pb";
import { useAccounts } from "@/hooks/use-accounts";
import { useDebouncedValue } from "@/hooks/use-debounced-value";
import { chatTitle } from "@/lib/chats";
import {
  EXPORT_CONTENT_OPTIONS,
  EXPORT_FORMATS,
  defaultExportValues,
  toExportRequest,
  toggleIn,
  validateExport,
} from "@/lib/exports";
import { toggleKind } from "@/lib/jobs";

export interface ExportChatRef {
  id: bigint;
  name: string;
}

interface Props {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Chats that are selected when the dialog opens. */
  initialChats?: ExportChatRef[];
  /** Called after the export was queued. */
  onCreated?: () => void;
}

const FORMAT_ORDER = EXPORT_FORMATS.map((f) => f.value);

/** The dialog that starts an export (plan 11, /exports). */
export function ExportDialog({ open, onOpenChange, initialChats = [], onCreated }: Props) {
  const queryClient = useQueryClient();
  const create = useMutation(ExportService.method.createExport);
  // Names of the selected chats. A chat that is selected stays in the list
  // when the search or the account changes.
  const [names, setNames] = useState(() => new Map(initialChats.map((c) => [c.id, c.name])));

  const form = useForm({
    defaultValues: defaultExportValues(initialChats.map((c) => c.id)),
    onSubmit: async ({ value }) => {
      try {
        await create.mutateAsync(toExportRequest(value));
      } catch (err) {
        toast.error(ConnectError.from(err).rawMessage);
        return;
      }
      toast.success("Export queued. The file is made in the background.");
      await queryClient.invalidateQueries({
        queryKey: createConnectQueryKey({
          schema: ExportService.method.listExports,
          cardinality: undefined,
        }),
      });
      onOpenChange(false);
      onCreated?.();
    },
  });

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-xl">
        <form
          className="space-y-5"
          onSubmit={(e) => {
            e.preventDefault();
            e.stopPropagation();
            void form.handleSubmit();
          }}
        >
          <DialogHeader>
            <DialogTitle>New export</DialogTitle>
            <DialogDescription>
              Make a ZIP file with chats and their media. You can download it when it is ready.
            </DialogDescription>
          </DialogHeader>

          <form.Field name="chatIds">
            {(field) => (
              <ChatPicker
                selected={field.state.value}
                names={names}
                onToggle={(chat, on) => {
                  setNames((prev) => new Map(prev).set(chat.id, chat.name));
                  // Use the updater form. "Select all shown" calls this once per
                  // chat in one tick, so field.state.value would be stale.
                  field.handleChange((prev) =>
                    on
                      ? [...prev.filter((i) => i !== chat.id), chat.id]
                      : prev.filter((i) => i !== chat.id),
                  );
                }}
              />
            )}
          </form.Field>

          <form.Field name="formats">
            {(field) => (
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium">Formats</legend>
                <div className="grid gap-2 sm:grid-cols-3">
                  {EXPORT_FORMATS.map((f) => {
                    const id = `format-${f.value}`;
                    return (
                      <div key={f.value} className="flex items-start gap-2">
                        <Checkbox
                          id={id}
                          className="mt-0.5"
                          checked={field.state.value.includes(f.value)}
                          onCheckedChange={(v) =>
                            field.handleChange(
                              toggleIn<ExportFormat>(
                                field.state.value,
                                f.value,
                                v === true,
                                FORMAT_ORDER,
                              ),
                            )
                          }
                        />
                        <Label htmlFor={id} className="flex flex-col items-start gap-0.5">
                          <span>{f.label}</span>
                          <span className="text-xs font-normal text-muted-foreground">
                            {f.hint}
                          </span>
                        </Label>
                      </div>
                    );
                  })}
                </div>
              </fieldset>
            )}
          </form.Field>

          <form.Field name="kinds">
            {(field) => (
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium">What to include</legend>
                <div className="grid gap-2 sm:grid-cols-2">
                  {EXPORT_CONTENT_OPTIONS.map((o) => {
                    const id = `export-kind-${o.kind}`;
                    return (
                      <div key={o.kind} className="flex items-start gap-2">
                        <Checkbox
                          id={id}
                          className="mt-0.5"
                          checked={field.state.value.includes(o.kind)}
                          disabled={o.locked}
                          onCheckedChange={(v) =>
                            field.handleChange(toggleKind(field.state.value, o.kind, v === true))
                          }
                        />
                        <Label htmlFor={id}>{o.label}</Label>
                      </div>
                    );
                  })}
                </div>
                <p className="text-xs text-muted-foreground">
                  Only files that are saved can go in the export. A missing file is marked in the
                  text.
                </p>
              </fieldset>
            )}
          </form.Field>

          <form.Subscribe selector={(s) => [s.values.from, s.values.to] as const}>
            {([from, to]) => (
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium">Date range (optional)</legend>
                <div className="flex flex-wrap items-center gap-2">
                  <form.Field name="from">
                    {(field) => (
                      <DatePick
                        label="From"
                        value={field.state.value}
                        onChange={field.handleChange}
                      />
                    )}
                  </form.Field>
                  <form.Field name="to">
                    {(field) => (
                      <DatePick
                        label="To"
                        value={field.state.value}
                        onChange={field.handleChange}
                      />
                    )}
                  </form.Field>
                </div>
                {from && to && to.getTime() < from.getTime() && (
                  <p role="alert" className="text-sm text-destructive">
                    The end date is before the start date
                  </p>
                )}
              </fieldset>
            )}
          </form.Subscribe>

          <DialogFooter className="items-center">
            <form.Subscribe selector={(s) => [s.isSubmitting, validateExport(s.values)] as const}>
              {([submitting, problem]) => (
                <>
                  {problem && <p className="mr-auto text-sm text-muted-foreground">{problem}</p>}
                  <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>
                    Cancel
                  </Button>
                  <Button type="submit" disabled={submitting || !!problem}>
                    Start export
                  </Button>
                </>
              )}
            </form.Subscribe>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

const PAGE_SIZE = 50;

/** Chat multi-select with search. It lists chats that have a backup job. */
function ChatPicker({
  selected,
  names,
  onToggle,
}: {
  selected: bigint[];
  names: ReadonlyMap<bigint, string>;
  onToggle: (chat: ExportChatRef, on: boolean) => void;
}) {
  const accounts = useAccounts();
  const [accountChoice, setAccountChoice] = useState<string | undefined>();
  const accountList = accounts.data?.accounts ?? [];
  const accountId = accountChoice ? BigInt(accountChoice) : accountList[0]?.id;

  const [search, setSearch] = useState("");
  const debounced = useDebouncedValue(search.trim(), 300);

  const query = useInfiniteQuery(
    ChatService.method.listChats,
    {
      accountId: accountId ?? 0n,
      search: debounced,
      hasJob: true,
      pageSize: PAGE_SIZE,
      pageToken: "",
    },
    {
      pageParamKey: "pageToken",
      getNextPageParam: (last) => last.nextPageToken || undefined,
      enabled: accountId !== undefined,
    },
  );
  const chats = useMemo(() => query.data?.pages.flatMap((p) => p.chats) ?? [], [query.data]);

  const shownIds = chats.map((c) => c.id);
  const shownSelected = shownIds.filter((i) => selected.includes(i)).length;

  return (
    <fieldset className="space-y-2">
      <legend className="text-sm font-medium">Chats</legend>
      <div className="flex flex-wrap items-center gap-2">
        {accountList.length > 1 && (
          <Select
            value={accountId?.toString()}
            onValueChange={(v) => {
              setAccountChoice(v);
            }}
          >
            <SelectTrigger className="w-48" aria-label="Account">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {accountList.map((a) => (
                <SelectItem key={a.id} value={a.id.toString()}>
                  {a.pushName || a.jid}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
        <div className="relative min-w-40 flex-1">
          <SearchIcon className="absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            className="pl-8"
            placeholder="Search chats"
            aria-label="Search chats to export"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
      </div>

      <div
        className="max-h-44 space-y-0.5 overflow-y-auto rounded-md border p-1"
        data-testid="export-chat-list"
      >
        {query.isPending && accountId !== undefined && (
          <p className="p-2 text-sm text-muted-foreground">Loading chats...</p>
        )}
        {query.data && chats.length === 0 && (
          <p className="p-2 text-sm text-muted-foreground">
            {debounced
              ? "No chat with backed up data matches."
              : "No chats with backed up data yet. Start a backup first."}
          </p>
        )}
        {chats.length > 0 && (
          <div className="flex items-center gap-2 border-b px-2 py-1">
            <Checkbox
              id="export-all-shown"
              checked={
                shownSelected === shownIds.length
                  ? true
                  : shownSelected > 0
                    ? "indeterminate"
                    : false
              }
              onCheckedChange={(v) => {
                for (const c of chats) {
                  if (selected.includes(c.id) !== (v === true)) {
                    onToggle({ id: c.id, name: chatTitle(c) }, v === true);
                  }
                }
              }}
            />
            <Label htmlFor="export-all-shown" className="text-xs text-muted-foreground">
              Select all shown
            </Label>
          </div>
        )}
        {chats.map((c) => {
          const id = `export-chat-${c.id}`;
          const title = chatTitle(c);
          return (
            <div key={c.id} className="flex items-center gap-2 rounded px-2 py-1 hover:bg-muted/60">
              <Checkbox
                id={id}
                checked={selected.includes(c.id)}
                onCheckedChange={(v) => onToggle({ id: c.id, name: title }, v === true)}
              />
              <Label htmlFor={id} className="min-w-0 flex-1 truncate font-normal">
                {title}
              </Label>
            </div>
          );
        })}
        {query.hasNextPage && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="w-full"
            disabled={query.isFetchingNextPage}
            onClick={() => void query.fetchNextPage()}
          >
            {query.isFetchingNextPage ? "Loading..." : "Load more"}
          </Button>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-1.5" data-testid="export-selected">
        <span className="text-xs text-muted-foreground">{selected.length} selected</span>
        {selected.slice(0, 8).map((id) => (
          <Badge key={id} variant="secondary">
            {names.get(id) || "Chat"}
          </Badge>
        ))}
        {selected.length > 8 && <Badge variant="outline">+{selected.length - 8}</Badge>}
      </div>
    </fieldset>
  );
}
