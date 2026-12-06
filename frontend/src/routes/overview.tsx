import { useQuery } from "@connectrpc/connect-query";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { SystemService } from "@/gen/wabkp/v1/system_pb";

export function Overview() {
  const { data, error, isPending } = useQuery(SystemService.method.getVersion);

  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-semibold">Overview</h1>
      <Card className="max-w-md">
        <CardHeader>
          <CardTitle>Server</CardTitle>
          <CardDescription>Build information from the backend.</CardDescription>
        </CardHeader>
        <CardContent className="space-y-2">
          {isPending && <Skeleton className="h-6 w-40" />}
          {error && <Badge variant="destructive">Backend unreachable: {error.message}</Badge>}
          {data && (
            <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
              <dt className="text-muted-foreground">Version</dt>
              <dd data-testid="version">{data.version}</dd>
              <dt className="text-muted-foreground">Commit</dt>
              <dd>{data.commit}</dd>
              <dt className="text-muted-foreground">Go</dt>
              <dd>{data.goVersion}</dd>
            </dl>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
