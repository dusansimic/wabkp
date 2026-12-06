import { timestampDate } from "@bufbuild/protobuf/wkt";
import { ConnectError } from "@connectrpc/connect";
import { createConnectQueryKey, useMutation, useQuery } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { format, formatDistanceToNow } from "date-fns";
import { DownloadIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { ExportDialog } from "@/components/export-dialog";
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Progress } from "@/components/ui/progress";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { type Export, ExportService, ExportState } from "@/gen/wabkp/v1/export_pb";
import {
  anyBusy,
  chatsSummary,
  exportDownloadUrl,
  exportPercent,
  exportStateStyle,
  formatLabel,
} from "@/lib/exports";
import { formatBytes } from "@/lib/storage";

const POLL_MS = 2000;

export function Exports() {
  const queryClient = useQueryClient();
  const list = useQuery(
    ExportService.method.listExports,
    {},
    // The list updates while an export runs.
    { refetchInterval: (q) => (anyBusy(q.state.data?.exports) ? POLL_MS : false) },
  );
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState<Export | undefined>();
  const remove = useMutation(ExportService.method.deleteExport, {
    onSuccess: async () => {
      toast.success("Export deleted");
      setDeleting(undefined);
      await queryClient.invalidateQueries({
        queryKey: createConnectQueryKey({
          schema: ExportService.method.listExports,
          cardinality: undefined,
        }),
      });
    },
    onError: (err) => toast.error(ConnectError.from(err).rawMessage),
  });

  const exports = list.data?.exports ?? [];
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 className="text-2xl font-semibold">Exports</h1>
          <p className="text-sm text-muted-foreground">
            ZIP files with chats, media, and an offline viewer.
          </p>
        </div>
        <Button onClick={() => setCreating(true)}>
          <PlusIcon data-icon="inline-start" />
          New export
        </Button>
      </div>

      {list.isPending && (
        <div className="space-y-2">
          {Array.from({ length: 3 }, (_, i) => (
            <Skeleton key={i} className="h-14 w-full" />
          ))}
        </div>
      )}
      {list.error && <p className="text-destructive">Cannot load exports: {list.error.message}</p>}
      {list.data && exports.length === 0 && (
        <p className="text-sm text-muted-foreground" data-testid="no-exports">
          No exports yet. Press New export.
        </p>
      )}
      {exports.length > 0 && (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Created</TableHead>
              <TableHead>Chats</TableHead>
              <TableHead>Formats</TableHead>
              <TableHead>State</TableHead>
              <TableHead className="min-w-44">Progress</TableHead>
              <TableHead className="text-right">Size</TableHead>
              <TableHead>Expires</TableHead>
              <TableHead className="text-right">Actions</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {exports.map((e) => (
              <ExportRow key={e.id} e={e} onDelete={() => setDeleting(e)} />
            ))}
          </TableBody>
        </Table>
      )}

      {creating && <ExportDialog open onOpenChange={(o) => !o && setCreating(false)} />}

      <AlertDialog open={!!deleting} onOpenChange={(o) => !o && setDeleting(undefined)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete this export?</AlertDialogTitle>
            <AlertDialogDescription>
              {deleting && deleting.state === ExportState.RUNNING
                ? "The export is still running. It stops and the file is removed."
                : "The ZIP file is removed. Your saved chats stay. You can make a new export."}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <Button
              variant="destructive"
              disabled={remove.isPending}
              onClick={() => deleting && remove.mutate({ id: deleting.id })}
            >
              Delete
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function ExportRow({ e, onDelete }: { e: Export; onDelete: () => void }) {
  const state = exportStateStyle(e.state);
  const busy = e.state === ExportState.QUEUED || e.state === ExportState.RUNNING;
  return (
    <TableRow data-testid="export-row">
      <TableCell
        title={e.createdAt ? format(timestampDate(e.createdAt), "PPpp") : undefined}
        className="whitespace-nowrap"
      >
        {e.createdAt ? formatDistanceToNow(timestampDate(e.createdAt), { addSuffix: true }) : "-"}
      </TableCell>
      <TableCell className="max-w-56">
        <div className="truncate" title={e.chats.map((c) => c.name).join(", ")}>
          {chatsSummary(e.chats)}
        </div>
        <div className="text-xs text-muted-foreground">
          {e.chats.length} {e.chats.length === 1 ? "chat" : "chats"}
          {(e.from || e.to) &&
            `, ${e.from ? format(timestampDate(e.from), "yyyy-MM-dd") : "start"} to ${
              e.to ? format(timestampDate(e.to), "yyyy-MM-dd") : "now"
            }`}
        </div>
      </TableCell>
      <TableCell>
        <div className="flex flex-wrap gap-1">
          {e.formats.map((f) => (
            <Badge key={f} variant="outline">
              {formatLabel(f)}
            </Badge>
          ))}
        </div>
      </TableCell>
      <TableCell>
        <Badge variant="outline" className={state.className} data-testid="export-state">
          {state.label}
        </Badge>
        {e.state === ExportState.FAILED && e.error && (
          <div className="mt-1 max-w-48 text-xs text-destructive">{e.error}</div>
        )}
      </TableCell>
      <TableCell>
        {busy ? (
          <div className="space-y-1 text-xs">
            <Progress value={exportPercent(e)} aria-label="Export progress" />
            <div className="tabular-nums text-muted-foreground">
              {e.chatsDone}/{e.chats.length} chats, {e.messagesWritten.toLocaleString()} messages,{" "}
              {e.mediaWritten.toLocaleString()} files
            </div>
          </div>
        ) : e.state === ExportState.DONE ? (
          <span className="text-xs text-muted-foreground tabular-nums">
            {e.messagesWritten.toLocaleString()} messages, {e.mediaWritten.toLocaleString()} files
          </span>
        ) : (
          <span className="text-muted-foreground">-</span>
        )}
      </TableCell>
      <TableCell className="text-right tabular-nums">
        {e.sizeBytes > 0n ? formatBytes(e.sizeBytes) : "-"}
      </TableCell>
      <TableCell
        className="whitespace-nowrap text-muted-foreground"
        title={e.expiresAt ? format(timestampDate(e.expiresAt), "PPpp") : undefined}
      >
        {e.expiresAt
          ? formatDistanceToNow(timestampDate(e.expiresAt), { addSuffix: true })
          : "never"}
      </TableCell>
      <TableCell>
        <div className="flex justify-end gap-1">
          {e.state === ExportState.DONE && (
            <Button size="sm" asChild>
              <a href={exportDownloadUrl(e)} download data-testid="export-download">
                <DownloadIcon data-icon="inline-start" />
                Download
              </a>
            </Button>
          )}
          <Button variant="ghost" size="icon-sm" aria-label="Delete export" onClick={onDelete}>
            <Trash2Icon />
          </Button>
        </div>
      </TableCell>
    </TableRow>
  );
}
