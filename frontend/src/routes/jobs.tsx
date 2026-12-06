import { timestampDate } from "@bufbuild/protobuf/wkt";
import { ConnectError, createClient } from "@connectrpc/connect";
import { useMutation } from "@tanstack/react-query";
import { formatDistanceToNow } from "date-fns";
import { MoreHorizontalIcon } from "lucide-react";
import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router";
import { toast } from "sonner";
import { BackupDialog } from "@/components/backup-dialog";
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
import { Checkbox } from "@/components/ui/checkbox";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Label } from "@/components/ui/label";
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
import { BackupService, type Job, type JobProgress } from "@/gen/wabkp/v1/backup_pb";
import { useJobProgress } from "@/hooks/use-job-progress";
import {
  fromJobConfig,
  jobActions,
  jobStateStyle,
  mediaDonePercent,
  modeLabel,
  sealedPercent,
  toJobConfig,
} from "@/lib/jobs";
import { transport } from "@/lib/rpc";
import { formatBytes } from "@/lib/storage";

const client = createClient(BackupService, transport);

function useAction<T>(fn: (id: bigint) => Promise<T>, ok: (r: T) => string) {
  return useMutation({
    mutationFn: fn,
    onSuccess: (r) => toast.success(ok(r)),
    onError: (err) => toast.error(ConnectError.from(err).rawMessage),
  });
}

export function Jobs() {
  const { jobs, reconnecting } = useJobProgress(0n);
  const [editing, setEditing] = useState<Job | undefined>();
  const [deleting, setDeleting] = useState<Job | undefined>();
  const [deleteData, setDeleteData] = useState(false);
  const [exporting, setExporting] = useState<Job | undefined>();
  const navigate = useNavigate();

  const pause = useAction(
    (id) => client.pauseJob({ id }),
    () => "Job paused",
  );
  const resume = useAction(
    (id) => client.resumeJob({ id }),
    () => "Job resumed",
  );
  const again = useAction(
    (id) => client.runSnapshotAgain({ id }),
    () => "Snapshot started again",
  );
  const retry = useAction(
    (id) => client.retryFailedMedia({ id }),
    (r) => `${r.queued} files queued again`,
  );
  const remove = useMutation({
    mutationFn: (v: { id: bigint; deleteData: boolean }) => client.deleteJob(v),
    onSuccess: () => {
      toast.success("Job deleted");
      setDeleting(undefined);
    },
    onError: (err) => toast.error(ConnectError.from(err).rawMessage),
  });

  const rows = useMemo(() => jobs ?? [], [jobs]);

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between gap-2">
        <h1 className="text-2xl font-semibold">Backup jobs</h1>
        {reconnecting && (
          <Badge variant="outline" className="text-amber-600">
            Connection lost. Trying again...
          </Badge>
        )}
      </div>

      {jobs === undefined && (
        <div className="space-y-2">
          {Array.from({ length: 3 }, (_, i) => (
            <Skeleton key={i} className="h-14 w-full" />
          ))}
        </div>
      )}
      {jobs && rows.length === 0 && (
        <p className="text-sm text-muted-foreground" data-testid="no-jobs">
          No backup jobs yet. Select chats on the chats page and press Back up.
        </p>
      )}
      {rows.length > 0 && (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Chat</TableHead>
              <TableHead>Mode</TableHead>
              <TableHead>State</TableHead>
              <TableHead className="min-w-56">Progress</TableHead>
              <TableHead className="text-right">Size</TableHead>
              <TableHead>Last run</TableHead>
              <TableHead className="w-10" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map(({ job, progress }) =>
              job ? (
                <JobRow
                  key={job.id}
                  job={job}
                  progress={progress}
                  onPause={() => pause.mutate(job.id)}
                  onResume={() => resume.mutate(job.id)}
                  onAgain={() => again.mutate(job.id)}
                  onRetry={() => retry.mutate(job.id)}
                  onEdit={() => setEditing(job)}
                  onExport={() => setExporting(job)}
                  onDelete={() => {
                    setDeleteData(false);
                    setDeleting(job);
                  }}
                />
              ) : null,
            )}
          </TableBody>
        </Table>
      )}

      {editing && (
        <BackupDialog
          open
          onOpenChange={(o) => !o && setEditing(undefined)}
          title={`Change job for ${editing.chatName || "chat"}`}
          description="New settings apply from now. Files you turn on are downloaded. Files you turn off stay saved."
          submitLabel="Save"
          initial={fromJobConfig(editing.config)}
          onSubmit={async (v) => {
            try {
              await client.updateJob({ id: editing.id, config: toJobConfig(v) });
              toast.success("Job changed");
            } catch (err) {
              toast.error(ConnectError.from(err).rawMessage);
              throw err;
            }
          }}
        />
      )}

      {exporting && (
        <ExportDialog
          open
          onOpenChange={(o) => !o && setExporting(undefined)}
          initialChats={[{ id: exporting.chatId, name: exporting.chatName }]}
          onCreated={() => void navigate("/exports")}
        />
      )}

      <AlertDialog open={!!deleting} onOpenChange={(o) => !o && setDeleting(undefined)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete this job?</AlertDialogTitle>
            <AlertDialogDescription>
              The job for {deleting?.chatName || "this chat"} stops. By default the saved messages
              and files stay.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <div className="flex items-start gap-2">
            <Checkbox
              id="delete-data"
              checked={deleteData}
              onCheckedChange={(v) => setDeleteData(v === true)}
            />
            <Label htmlFor="delete-data" className="flex flex-col items-start gap-0.5">
              <span>Also delete the saved data of this chat</span>
              <span className="text-xs font-normal text-destructive">
                Messages and files are removed. You cannot undo this.
              </span>
            </Label>
          </div>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <Button
              variant="destructive"
              disabled={remove.isPending}
              onClick={() => deleting && remove.mutate({ id: deleting.id, deleteData })}
            >
              Delete
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

interface RowProps {
  job: Job;
  progress: JobProgress | undefined;
  onPause: () => void;
  onResume: () => void;
  onAgain: () => void;
  onRetry: () => void;
  onEdit: () => void;
  onExport: () => void;
  onDelete: () => void;
}

function JobRow({ job, progress, ...act }: RowProps) {
  const state = jobStateStyle(job.state, job.paused);
  const actions = jobActions(job, progress);
  const media = progress?.media;
  const accountNote =
    job.accountStatus && job.accountStatus !== "connected"
      ? `Account: ${job.accountStatus}${job.accountStatusDetail ? ` (${job.accountStatusDetail})` : ""}`
      : "";
  return (
    <TableRow data-testid="job-row">
      <TableCell>
        <Link to={`/chats/${job.chatId}`} className="font-medium hover:underline">
          {job.chatName || "Unnamed chat"}
        </Link>
        <div className="text-xs text-muted-foreground">{job.accountName}</div>
      </TableCell>
      <TableCell>{modeLabel(job.config?.mode)}</TableCell>
      <TableCell>
        <Badge variant="outline" className={state.className} data-testid="job-state">
          {state.label}
        </Badge>
        {(job.stateDetail || accountNote) && (
          <div className="mt-1 max-w-48 text-xs text-muted-foreground">
            {job.stateDetail || accountNote}
          </div>
        )}
      </TableCell>
      <TableCell>
        {progress ? (
          <div className="space-y-1.5 text-xs">
            <div>
              <div className="flex justify-between">
                <span>Messages</span>
                <span className="tabular-nums text-muted-foreground">
                  {(progress.sealedMessages + progress.stagedMessages).toLocaleString()}
                </span>
              </div>
              <Progress value={sealedPercent(progress)} aria-label="Messages sealed" />
            </div>
            {media && (
              <div>
                <div className="flex justify-between">
                  <span>Media</span>
                  <span className="tabular-nums text-muted-foreground">
                    {media.stored.toString()} stored, {media.pending.toString()} pending
                    {media.failed > 0n && `, ${media.failed.toString()} failed`}
                    {media.unavailable > 0n && `, ${media.unavailable.toString()} gone`}
                  </span>
                </div>
                <Progress value={mediaDonePercent(media)} aria-label="Media done" />
              </div>
            )}
          </div>
        ) : (
          <span className="text-muted-foreground">-</span>
        )}
      </TableCell>
      <TableCell className="text-right tabular-nums">
        {progress && progress.mediaBytes > 0n ? formatBytes(progress.mediaBytes) : "-"}
      </TableCell>
      <TableCell className="text-muted-foreground">
        {job.lastRunAt
          ? formatDistanceToNow(timestampDate(job.lastRunAt), { addSuffix: true })
          : "-"}
      </TableCell>
      <TableCell>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon-sm" aria-label="Job actions">
              <MoreHorizontalIcon />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {actions.pause && <DropdownMenuItem onClick={act.onPause}>Pause</DropdownMenuItem>}
            {actions.resume && <DropdownMenuItem onClick={act.onResume}>Resume</DropdownMenuItem>}
            {actions.runAgain && (
              <DropdownMenuItem onClick={act.onAgain}>Run again</DropdownMenuItem>
            )}
            {actions.retryFailed && (
              <DropdownMenuItem onClick={act.onRetry}>Retry failed media</DropdownMenuItem>
            )}
            <DropdownMenuItem onClick={act.onEdit}>Edit</DropdownMenuItem>
            <DropdownMenuItem onClick={act.onExport}>Export</DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem variant="destructive" onClick={act.onDelete}>
              Delete
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </TableCell>
    </TableRow>
  );
}
