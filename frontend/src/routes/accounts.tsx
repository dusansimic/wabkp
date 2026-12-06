import { PlusIcon } from "lucide-react";
import { Link } from "react-router";
import { AccountCard } from "@/components/account-card";
import { Button } from "@/components/ui/button";
import { Card, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { useAccounts } from "@/hooks/use-accounts";

export function Accounts() {
  const { data, error, isPending } = useAccounts();

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between gap-2">
        <h1 className="text-2xl font-semibold">Accounts</h1>
        <Button asChild>
          <Link to="/accounts/new">
            <PlusIcon data-icon="inline-start" />
            Link account
          </Link>
        </Button>
      </div>

      {isPending && <Skeleton className="h-40 max-w-md" />}
      {error && <p className="text-destructive">Cannot load accounts: {error.message}</p>}
      {data && data.accounts.length === 0 && (
        <Card className="max-w-md">
          <CardHeader>
            <CardTitle>No account linked yet</CardTitle>
            <CardDescription>
              Link your WhatsApp account as a companion device (like WhatsApp Web). Then you can
              choose which chats to back up.
            </CardDescription>
          </CardHeader>
        </Card>
      )}
      {data && data.accounts.length > 0 && (
        <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
          {data.accounts.map((a) => (
            <AccountCard key={a.id} account={a} showActions />
          ))}
        </div>
      )}
    </div>
  );
}
