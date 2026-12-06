import { ConnectError } from "@connectrpc/connect";
import { useMutation } from "@connectrpc/connect-query";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import { formatDistanceToNow } from "date-fns";
import {
  MessagesSquareIcon,
  PlugIcon,
  TriangleAlertIcon,
  Trash2Icon,
  UnlinkIcon,
} from "lucide-react";
import { useState } from "react";
import { Link } from "react-router";
import { toast } from "sonner";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Progress } from "@/components/ui/progress";
import { useInvalidateAccounts } from "@/hooks/use-accounts";
import { type Account, AccountService, AccountStatus } from "@/gen/wabkp/v1/account_pb";
import { isHistorySyncing } from "@/lib/chats";
import { CLIENT_OUTDATED, canReconnect, canUnlink, formatJid, statusStyle } from "@/lib/account";

export function AccountStatusBadge({ status }: { status: AccountStatus }) {
  const style = statusStyle(status);
  return (
    <Badge variant="outline" className={style.className} data-testid="account-status">
      {style.label}
    </Badge>
  );
}

function statusLine(account: Account): string | undefined {
  if (account.status === AccountStatus.BANNED && account.bannedUntil) {
    return `Banned until ${timestampDate(account.bannedUntil).toLocaleString()}`;
  }
  if (account.statusDetail && account.statusDetail !== CLIENT_OUTDATED) {
    return account.statusDetail;
  }
  return undefined;
}

/** One linked account with its status. `showActions` adds the buttons. */
export function AccountCard({
  account,
  showActions = false,
}: {
  account: Account;
  showActions?: boolean;
}) {
  const detail = statusLine(account);
  return (
    <Card data-testid="account-card">
      <CardHeader>
        <CardTitle className="flex items-center justify-between gap-2">
          <span className="truncate">{account.pushName || "Unnamed account"}</span>
          <AccountStatusBadge status={account.status} />
        </CardTitle>
        <CardDescription className="font-mono">{formatJid(account.jid)}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-3 text-sm">
        <div className="text-muted-foreground">
          {account.lastConnectedAt
            ? `Last connected ${formatDistanceToNow(timestampDate(account.lastConnectedAt), { addSuffix: true })}`
            : "Never connected"}
        </div>
        {detail && <div className="text-muted-foreground">{detail}</div>}
        {account.status !== AccountStatus.UNLINKED && isHistorySyncing(account.historyProgress) && (
          <div className="space-y-1" data-testid="history-progress">
            <div className="flex justify-between">
              <span>Loading chat history</span>
              <span className="text-muted-foreground">{account.historyProgress}%</span>
            </div>
            <Progress value={account.historyProgress} />
          </div>
        )}
        {account.statusDetail === CLIENT_OUTDATED && (
          <Alert variant="destructive">
            <TriangleAlertIcon />
            <AlertTitle>Update wabkp</AlertTitle>
            <AlertDescription>
              WhatsApp rejects this version of wabkp. Update to the latest version, then reconnect.
            </AlertDescription>
          </Alert>
        )}
      </CardContent>
      {showActions && (
        <CardFooter className="flex flex-wrap gap-2">
          <AccountActions account={account} />
        </CardFooter>
      )}
    </Card>
  );
}

function AccountActions({ account }: { account: Account }) {
  const invalidate = useInvalidateAccounts();
  const onError = (err: unknown) => toast.error(ConnectError.from(err).rawMessage);

  const reconnect = useMutation(AccountService.method.reconnect, {
    onSuccess: () => {
      toast.success("Reconnecting");
      void invalidate();
    },
    onError,
  });
  const unlink = useMutation(AccountService.method.unlink, {
    onSuccess: () => {
      toast.success("Account unlinked. Backed up data is kept.");
      void invalidate();
    },
    onError,
  });
  const remove = useMutation(AccountService.method.deleteAccount, {
    onSuccess: () => {
      toast.success("Account deleted");
      void invalidate();
    },
    onError,
  });

  const [unlinkOpen, setUnlinkOpen] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleteData, setDeleteData] = useState(false);

  return (
    <>
      <Button variant="outline" size="sm" asChild>
        <Link to={`/accounts/${account.id}/chats`}>
          <MessagesSquareIcon data-icon="inline-start" />
          Chats
        </Link>
      </Button>
      {canReconnect(account.status) && (
        <Button
          variant="outline"
          size="sm"
          disabled={reconnect.isPending}
          onClick={() => reconnect.mutate({ id: account.id })}
        >
          <PlugIcon data-icon="inline-start" />
          Reconnect
        </Button>
      )}
      {canUnlink(account.status) && (
        <Button variant="outline" size="sm" onClick={() => setUnlinkOpen(true)}>
          <UnlinkIcon data-icon="inline-start" />
          Unlink
        </Button>
      )}
      <Button variant="destructive" size="sm" onClick={() => setDeleteOpen(true)}>
        <Trash2Icon data-icon="inline-start" />
        Delete
      </Button>

      <AlertDialog open={unlinkOpen} onOpenChange={setUnlinkOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Unlink this account?</AlertDialogTitle>
            <AlertDialogDescription>
              wabkp is removed from the linked devices of the phone and stops to receive messages.
              Everything already backed up stays. You can link the account again later.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => unlink.mutate({ id: account.id })}>
              Unlink
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog
        open={deleteOpen}
        onOpenChange={(open) => {
          setDeleteOpen(open);
          if (!open) setDeleteData(false);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete this account?</AlertDialogTitle>
            <AlertDialogDescription>
              The account and its device keys are removed from wabkp. If the connection is up, the
              device is also removed from the phone.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <div className="flex items-start gap-2">
            <Checkbox
              id={`delete-data-${account.id}`}
              checked={deleteData}
              onCheckedChange={(v) => setDeleteData(v === true)}
            />
            <Label htmlFor={`delete-data-${account.id}`} className="leading-snug">
              Also delete all backed up data of this account (chats, messages, media). This cannot
              be undone.
            </Label>
          </div>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => remove.mutate({ id: account.id, deleteData })}
            >
              Delete
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}
