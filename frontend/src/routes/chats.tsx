import { timestampDate } from "@bufbuild/protobuf/wkt";
import { ConnectError } from "@connectrpc/connect";
import { useInfiniteQuery, useMutation } from "@connectrpc/connect-query";
import { ArchiveIcon, PinIcon, RefreshCwIcon, SearchIcon } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { toast } from "sonner";
import { AccountStatusBadge } from "@/components/account-card";
import { BackupDialog } from "@/components/backup-dialog";
import { ExportDialog } from "@/components/export-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Progress } from "@/components/ui/progress";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useAccounts } from "@/hooks/use-accounts";
import { useDebouncedValue } from "@/hooks/use-debounced-value";
import { BackupService } from "@/gen/wabkp/v1/backup_pb";
import { type Chat, ChatKind, ChatService } from "@/gen/wabkp/v1/chat_pb";
import {
  KIND_FILTERS,
  chatTitle,
  initials,
  isHistorySyncing,
  kindStyle,
  lastMessageText,
} from "@/lib/chats";
import { formatJid } from "@/lib/account";
import { defaultFormValues, isJobBusy, jobStateStyle, toJobConfig } from "@/lib/jobs";
import { useChatSelection } from "@/stores/chat-selection";

const PAGE_SIZE = 50;

function parseAccountId(raw: string | undefined): bigint | undefined {
  return raw && /^\d+$/.test(raw) ? BigInt(raw) : undefined;
}

export function Chats() {
  const { id } = useParams();
  const accountId = parseAccountId(id);
  if (accountId === undefined) {
    return <p className="text-destructive">Invalid account.</p>;
  }
  return <ChatList accountId={accountId} />;
}

function ChatList({ accountId }: { accountId: bigint }) {
  const accounts = useAccounts();
  const account = accounts.data?.accounts.find((a) => a.id === accountId);
  const syncing = account ? isHistorySyncing(account.historyProgress) : false;

  const [search, setSearch] = useState("");
  const [kindFilter, setKindFilter] = useState("all");
  const [includeArchived, setIncludeArchived] = useState(true);
  const debouncedSearch = useDebouncedValue(search.trim(), 300);
  const kind = KIND_FILTERS.find((k) => k.value === kindFilter)?.kind;

  const query = useInfiniteQuery(
    ChatService.method.listChats,
    {
      accountId,
      kinds: kind === undefined ? [] : [kind],
      search: debouncedSearch,
      archived: includeArchived ? undefined : false,
      pageSize: PAGE_SIZE,
      pageToken: "",
    },
    {
      pageParamKey: "pageToken",
      getNextPageParam: (last) => last.nextPageToken || undefined,
      // New chats and names arrive while the history is loading.
      refetchInterval: (q) =>
        syncing ||
        q.state.data?.pages.some((p) =>
          p.chats.some((c) => c.jobState !== 0 && isJobBusy(c.jobState)),
        )
          ? 5000
          : false,
    },
  );
  const chats = useMemo(() => query.data?.pages.flatMap((p) => p.chats) ?? [], [query.data]);

  const refresh = useMutation(ChatService.method.refreshChatNames, {
    onSuccess: () => toast.success("Reloading names in the background"),
    onError: (err) => toast.error(ConnectError.from(err).rawMessage),
  });

  const setAccount = useChatSelection((s) => s.setAccount);
  useEffect(() => setAccount(accountId), [accountId, setAccount]);

  return (
    <div className="space-y-4 pb-20">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="space-y-1">
          <h1 className="text-2xl font-semibold">Chats</h1>
          {account && (
            <div className="flex items-center gap-2 text-sm text-muted-foreground">
              <span>
                {account.pushName || "Unnamed account"} ({formatJid(account.jid)})
              </span>
              <AccountStatusBadge status={account.status} />
            </div>
          )}
        </div>
        <Button
          variant="outline"
          size="sm"
          disabled={refresh.isPending}
          onClick={() => refresh.mutate({ accountId })}
        >
          <RefreshCwIcon data-icon="inline-start" />
          Refresh names
        </Button>
      </div>

      {account && syncing && (
        <div className="max-w-md space-y-1" data-testid="history-progress">
          <div className="flex justify-between text-sm">
            <span>Loading chat history from your phone</span>
            <span className="text-muted-foreground">{account.historyProgress}%</span>
          </div>
          <Progress value={account.historyProgress} />
        </div>
      )}

      <div className="flex flex-wrap items-center gap-3">
        <div className="relative w-full max-w-xs">
          <SearchIcon className="absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            className="pl-8"
            placeholder="Search name or number"
            aria-label="Search chats"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
        <Select value={kindFilter} onValueChange={setKindFilter}>
          <SelectTrigger className="w-40" aria-label="Filter by kind">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {KIND_FILTERS.map((k) => (
              <SelectItem key={k.value} value={k.value}>
                {k.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <div className="flex items-center gap-2">
          <Switch
            id="include-archived"
            checked={includeArchived}
            onCheckedChange={setIncludeArchived}
          />
          <Label htmlFor="include-archived">Archived chats</Label>
        </div>
      </div>

      {query.isPending && (
        <div className="space-y-2">
          {Array.from({ length: 6 }, (_, i) => (
            <Skeleton key={i} className="h-12 w-full" />
          ))}
        </div>
      )}
      {query.error && <p className="text-destructive">Cannot load chats: {query.error.message}</p>}
      {query.data && chats.length === 0 && (
        <p className="text-sm text-muted-foreground" data-testid="no-chats">
          {debouncedSearch || kind !== undefined || !includeArchived
            ? "No chat matches the filters."
            : syncing
              ? "No chats yet. They show up while the history loads."
              : "No chats yet."}
        </p>
      )}
      {chats.length > 0 && <ChatTable chats={chats} />}
      {query.hasNextPage && (
        <div className="flex justify-center">
          <Button
            variant="outline"
            disabled={query.isFetchingNextPage}
            onClick={() => void query.fetchNextPage()}
          >
            {query.isFetchingNextPage ? "Loading..." : "Load more"}
          </Button>
        </div>
      )}

      <SelectionBar chats={chats} />
    </div>
  );
}

function ChatTable({ chats }: { chats: Chat[] }) {
  const selected = useChatSelection((s) => s.selected);
  const toggle = useChatSelection((s) => s.toggle);
  const setMany = useChatSelection((s) => s.setMany);

  const ids = chats.map((c) => c.id);
  const selectedCount = ids.filter((i) => selected.has(i)).length;
  const allSelected = selectedCount === ids.length;

  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead className="w-10">
            <Checkbox
              aria-label="Select all loaded chats"
              checked={allSelected ? true : selectedCount > 0 ? "indeterminate" : false}
              onCheckedChange={(v) => setMany(ids, v === true)}
            />
          </TableHead>
          <TableHead>Chat</TableHead>
          <TableHead>Kind</TableHead>
          <TableHead>Backup</TableHead>
          <TableHead>Last message</TableHead>
          <TableHead className="text-right">In inbox</TableHead>
          <TableHead className="w-16" />
        </TableRow>
      </TableHeader>
      <TableBody>
        {chats.map((chat) => (
          <ChatRow
            key={chat.id}
            chat={chat}
            selected={selected.has(chat.id)}
            onToggle={() => toggle(chat.id)}
          />
        ))}
      </TableBody>
    </Table>
  );
}

function ChatRow({
  chat,
  selected,
  onToggle,
}: {
  chat: Chat;
  selected: boolean;
  onToggle: () => void;
}) {
  const title = chatTitle(chat);
  const kind = kindStyle(chat.kind);
  return (
    <TableRow data-state={selected ? "selected" : undefined} data-testid="chat-row">
      <TableCell>
        <Checkbox aria-label={`Select ${title}`} checked={selected} onCheckedChange={onToggle} />
      </TableCell>
      <TableCell>
        <div className="flex items-center gap-3">
          <div
            aria-hidden
            className="flex size-9 shrink-0 items-center justify-center rounded-full bg-muted text-sm font-medium"
          >
            {initials(title)}
          </div>
          <div className="min-w-0">
            <Link
              to={`/chats/${chat.id}`}
              className="block truncate font-medium hover:underline"
              data-testid="chat-link"
            >
              {title}
            </Link>
            {chat.name && chat.kind === ChatKind.DM && (
              <div className="truncate text-xs text-muted-foreground">{formatJid(chat.jid)}</div>
            )}
          </div>
        </div>
      </TableCell>
      <TableCell>
        <Badge variant="outline" className={kind.className}>
          {kind.label}
        </Badge>
      </TableCell>
      <TableCell>
        {chat.jobState !== 0 ? (
          <Badge
            variant="outline"
            className={jobStateStyle(chat.jobState, chat.jobPaused).className}
            data-testid="chat-job-state"
          >
            {jobStateStyle(chat.jobState, chat.jobPaused).label}
          </Badge>
        ) : (
          <span className="text-muted-foreground">-</span>
        )}
      </TableCell>
      <TableCell
        className="text-muted-foreground"
        title={chat.lastMsgAt ? timestampDate(chat.lastMsgAt).toLocaleString() : undefined}
      >
        {lastMessageText(chat)}
      </TableCell>
      <TableCell className="text-right tabular-nums">
        {chat.inboxMessageCount > 0n ? chat.inboxMessageCount.toLocaleString() : "-"}
      </TableCell>
      <TableCell>
        <div className="flex items-center justify-end gap-1.5 text-muted-foreground">
          {chat.pinned && <PinIcon className="size-4" aria-label="Pinned" />}
          {chat.archived && <ArchiveIcon className="size-4" aria-label="Archived" />}
        </div>
      </TableCell>
    </TableRow>
  );
}

/** The bar at the bottom. It shows the number of selected chats. */
function SelectionBar({ chats }: { chats: Chat[] }) {
  const selected = useChatSelection((s) => s.selected);
  const clear = useChatSelection((s) => s.clear);
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [exporting, setExporting] = useState(false);
  const create = useMutation(BackupService.method.createJobs);
  const count = selected.size;
  if (count === 0) return null;
  return (
    <div
      className="fixed inset-x-0 bottom-0 z-20 border-t bg-background/95 backdrop-blur"
      data-testid="selection-bar"
    >
      <div className="mx-auto flex max-w-6xl items-center justify-between gap-3 px-4 py-3">
        <span className="text-sm font-medium">{count} selected</span>
        <div className="flex items-center gap-2">
          <Button variant="ghost" size="sm" onClick={clear}>
            Clear
          </Button>
          <Button variant="outline" size="sm" onClick={() => setExporting(true)}>
            Export
          </Button>
          <Button size="sm" onClick={() => setOpen(true)}>
            Back up {count} {count === 1 ? "chat" : "chats"}
          </Button>
        </div>
      </div>
      {exporting && (
        <ExportDialog
          open
          onOpenChange={setExporting}
          initialChats={chats
            .filter((c) => selected.has(c.id))
            .map((c) => ({ id: c.id, name: chatTitle(c) }))}
          onCreated={() => void navigate("/exports")}
        />
      )}
      {open && (
        <BackupDialog
          open
          onOpenChange={setOpen}
          title={`Back up ${count} ${count === 1 ? "chat" : "chats"}`}
          description="Choose how and what to save."
          submitLabel="Start backup"
          initial={defaultFormValues()}
          onSubmit={async (values) => {
            try {
              await create.mutateAsync({ chatIds: [...selected], config: toJobConfig(values) });
            } catch (err) {
              // The server names the chat that already has a job.
              toast.error(ConnectError.from(err).rawMessage);
              throw err;
            }
            toast.success(`Backup started for ${count} ${count === 1 ? "chat" : "chats"}`);
            clear();
            await navigate("/jobs");
          }}
        />
      )}
    </div>
  );
}
