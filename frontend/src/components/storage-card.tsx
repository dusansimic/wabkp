import { useQuery } from "@connectrpc/connect-query";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { Skeleton } from "@/components/ui/skeleton";
import { SystemService } from "@/gen/wabkp/v1/system_pb";
import { MEDIA_STATE_ORDER, formatBytes, formatRatio, storedPercent } from "@/lib/storage";

/** Overview card: size of messages (raw and stored), media by kind, inbox. */
export function StorageCard() {
  const { data, error, isPending } = useQuery(
    SystemService.method.getStorageStats,
    {},
    { refetchInterval: 30_000 },
  );

  return (
    <Card className="max-w-2xl" data-testid="storage-card">
      <CardHeader>
        <CardTitle>Storage</CardTitle>
        <CardDescription>
          Messages are compressed in segments. Media files are stored as they are.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-5">
        {isPending && <Skeleton className="h-24 w-full" />}
        {error && <p className="text-destructive">Cannot load storage stats: {error.message}</p>}
        {data && (
          <>
            <section className="space-y-2">
              <div className="flex items-baseline justify-between gap-2">
                <h3 className="text-sm font-medium">Messages</h3>
                <span className="text-sm text-muted-foreground" data-testid="ratio">
                  Ratio {formatRatio(data.compressionRatio)}
                </span>
              </div>
              <Progress value={storedPercent(data.messageRawBytes, data.messageStoredBytes)} />
              <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
                <dt className="text-muted-foreground">Raw</dt>
                <dd data-testid="raw-bytes">{formatBytes(data.messageRawBytes)}</dd>
                <dt className="text-muted-foreground">Stored</dt>
                <dd data-testid="stored-bytes">{formatBytes(data.messageStoredBytes)}</dd>
                <dt className="text-muted-foreground">Sealed</dt>
                <dd>
                  {data.sealedMessages.toLocaleString()} messages in{" "}
                  {data.segmentCount.toLocaleString()} segments
                </dd>
                <dt className="text-muted-foreground">Staged</dt>
                <dd>
                  {data.stagedMessages.toLocaleString()} messages ({formatBytes(data.stagedBytes)})
                </dd>
              </dl>
            </section>

            <section className="space-y-2">
              <h3 className="text-sm font-medium">Media</h3>
              {data.media.length === 0 ? (
                <p className="text-sm text-muted-foreground">No media stored yet.</p>
              ) : (
                <dl className="grid grid-cols-[auto_1fr_auto] gap-x-4 gap-y-1 text-sm">
                  {data.media.map((m) => (
                    <div key={m.kind} className="contents">
                      <dt className="text-muted-foreground capitalize">{m.kind}</dt>
                      <dd className="tabular-nums">{m.storedCount.toLocaleString()} files</dd>
                      <dd className="text-right tabular-nums">{formatBytes(m.storedBytes)}</dd>
                    </div>
                  ))}
                </dl>
              )}
              <div className="flex flex-wrap gap-1.5">
                {MEDIA_STATE_ORDER.filter(([key]) => (data.mediaStateCounts[key] ?? 0n) > 0n).map(
                  ([key, label]) => (
                    <Badge key={key} variant="outline">
                      {label} {data.mediaStateCounts[key]!.toLocaleString()}
                    </Badge>
                  ),
                )}
              </div>
            </section>

            <section className="space-y-2">
              <h3 className="text-sm font-medium">History inbox</h3>
              <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
                <dt className="text-muted-foreground">Raw</dt>
                <dd>{formatBytes(data.inboxRawBytes)}</dd>
                <dt className="text-muted-foreground">Stored</dt>
                <dd>
                  {formatBytes(data.inboxStoredBytes)} in {data.inboxBlobCount.toLocaleString()}{" "}
                  chunks
                </dd>
              </dl>
            </section>
          </>
        )}
      </CardContent>
    </Card>
  );
}
