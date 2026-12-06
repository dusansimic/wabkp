import { useQuery } from "@connectrpc/connect-query";
import { Link } from "react-router";
import { AccountCard } from "@/components/account-card";
import { StorageCard } from "@/components/storage-card";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { useAccounts } from "@/hooks/use-accounts";
import { SystemService } from "@/gen/wabkp/v1/system_pb";

export function Overview() {
  const { data, error, isPending } = useQuery(SystemService.method.getVersion);

  const accounts = useAccounts();

  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-semibold">Overview</h1>
      <section className="space-y-3">
        <div className="flex items-center justify-between gap-2">
          <h2 className="text-lg font-medium">Accounts</h2>
          <Button variant="outline" size="sm" asChild>
            <Link to="/accounts/new">Link account</Link>
          </Button>
        </div>
        {accounts.isPending && <Skeleton className="h-32 max-w-md" />}
        {accounts.error && (
          <p className="text-destructive">Cannot load accounts: {accounts.error.message}</p>
        )}
        {accounts.data && accounts.data.accounts.length === 0 && (
          <p className="text-sm text-muted-foreground">
            No account linked yet.{" "}
            <Link to="/accounts/new" className="underline">
              Link your WhatsApp account
            </Link>
            .
          </p>
        )}
        {accounts.data && accounts.data.accounts.length > 0 && (
          <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
            {accounts.data.accounts.map((a) => (
              <AccountCard key={a.id} account={a} />
            ))}
          </div>
        )}
      </section>
      <StorageCard />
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
