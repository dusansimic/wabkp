import { ConnectError } from "@connectrpc/connect";
import { createConnectQueryKey, useMutation, useQuery } from "@connectrpc/connect-query";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import { useQueryClient } from "@tanstack/react-query";
import { useForm } from "@tanstack/react-form";
import { formatDistanceToNow } from "date-fns";
import { toast } from "sonner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { AuthService, type Session } from "@/gen/wabkp/v1/auth_pb";
import { describeUserAgent } from "@/lib/user-agent";

const MIN_PASSWORD_LENGTH = 8;

function relative(ts: Session["lastSeenAt"]) {
  return ts ? formatDistanceToNow(timestampDate(ts), { addSuffix: true }) : "-";
}

export function Settings() {
  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-semibold">Settings</h1>
      <PasswordCard />
      <SessionsCard />
    </div>
  );
}

function PasswordCard() {
  const queryClient = useQueryClient();
  const change = useMutation(AuthService.method.changePassword);
  const form = useForm({
    defaultValues: { currentPassword: "", newPassword: "", confirmPassword: "" },
    onSubmit: async ({ value, formApi }) => {
      try {
        const res = await change.mutateAsync({
          currentPassword: value.currentPassword,
          newPassword: value.newPassword,
        });
        toast.success(
          res.revokedSessions > 0n
            ? `Password changed. ${res.revokedSessions} other session(s) logged out.`
            : "Password changed.",
        );
        formApi.reset();
        await queryClient.invalidateQueries({
          queryKey: createConnectQueryKey({
            schema: AuthService.method.listSessions,
            cardinality: undefined,
          }),
        });
      } catch (err) {
        toast.error(ConnectError.from(err).rawMessage);
      }
    },
  });

  return (
    <Card className="max-w-md">
      <form
        onSubmit={(e) => {
          e.preventDefault();
          e.stopPropagation();
          void form.handleSubmit();
        }}
      >
        <CardHeader>
          <CardTitle>Change password</CardTitle>
          <CardDescription>
            Other devices are logged out after the change. This device stays logged in.
          </CardDescription>
        </CardHeader>
        <CardContent className="mt-6 space-y-4">
          <form.Field
            name="currentPassword"
            validators={{
              onSubmit: ({ value }) => (value ? undefined : "Enter your current password"),
            }}
          >
            {(field) => (
              <div className="space-y-2">
                <Label htmlFor={field.name}>Current password</Label>
                <Input
                  id={field.name}
                  type="password"
                  autoComplete="current-password"
                  value={field.state.value}
                  onBlur={field.handleBlur}
                  onChange={(e) => field.handleChange(e.target.value)}
                />
                {field.state.meta.errors.length > 0 && (
                  <p className="text-sm text-destructive">{field.state.meta.errors.join(", ")}</p>
                )}
              </div>
            )}
          </form.Field>
          <form.Field
            name="newPassword"
            validators={{
              onSubmit: ({ value }) =>
                value.length >= MIN_PASSWORD_LENGTH
                  ? undefined
                  : `Use at least ${MIN_PASSWORD_LENGTH} characters`,
            }}
          >
            {(field) => (
              <div className="space-y-2">
                <Label htmlFor={field.name}>New password</Label>
                <Input
                  id={field.name}
                  type="password"
                  autoComplete="new-password"
                  value={field.state.value}
                  onBlur={field.handleBlur}
                  onChange={(e) => field.handleChange(e.target.value)}
                />
                {field.state.meta.errors.length > 0 && (
                  <p className="text-sm text-destructive">{field.state.meta.errors.join(", ")}</p>
                )}
              </div>
            )}
          </form.Field>
          <form.Field
            name="confirmPassword"
            validators={{
              onSubmit: ({ value, fieldApi }) =>
                value === fieldApi.form.getFieldValue("newPassword")
                  ? undefined
                  : "Passwords do not match",
            }}
          >
            {(field) => (
              <div className="space-y-2">
                <Label htmlFor={field.name}>Repeat new password</Label>
                <Input
                  id={field.name}
                  type="password"
                  autoComplete="new-password"
                  value={field.state.value}
                  onBlur={field.handleBlur}
                  onChange={(e) => field.handleChange(e.target.value)}
                />
                {field.state.meta.errors.length > 0 && (
                  <p className="text-sm text-destructive">{field.state.meta.errors.join(", ")}</p>
                )}
              </div>
            )}
          </form.Field>
        </CardContent>
        <CardFooter className="mt-6">
          <form.Subscribe selector={(s) => s.isSubmitting}>
            {(isSubmitting) => (
              <Button type="submit" disabled={isSubmitting}>
                {isSubmitting ? "Saving..." : "Change password"}
              </Button>
            )}
          </form.Subscribe>
        </CardFooter>
      </form>
    </Card>
  );
}

function SessionsCard() {
  const queryClient = useQueryClient();
  const { data, error, isPending } = useQuery(AuthService.method.listSessions);
  const refresh = () =>
    queryClient.invalidateQueries({
      queryKey: createConnectQueryKey({
        schema: AuthService.method.listSessions,
        cardinality: undefined,
      }),
    });
  const revoke = useMutation(AuthService.method.revokeSession, {
    onSuccess: async () => {
      toast.success("Session revoked.");
      await refresh();
    },
    onError: (err) => toast.error(err.rawMessage),
  });
  const revokeOthers = useMutation(AuthService.method.revokeOtherSessions, {
    onSuccess: async (res) => {
      toast.success(`${res.revokedSessions} other session(s) revoked.`);
      await refresh();
    },
    onError: (err) => toast.error(err.rawMessage),
  });

  const sessions = data?.sessions ?? [];
  const hasOthers = sessions.some((s) => !s.current);

  return (
    <Card>
      <CardHeader>
        <CardTitle>Sessions</CardTitle>
        <CardDescription>Devices that are logged in to this account.</CardDescription>
        <CardAction>
          <Button
            variant="outline"
            size="sm"
            disabled={!hasOthers || revokeOthers.isPending}
            onClick={() => revokeOthers.mutate({})}
          >
            Revoke all others
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent>
        {isPending && <Skeleton className="h-24 w-full" />}
        {error && <p className="text-sm text-destructive">{error.rawMessage}</p>}
        {data && (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Device</TableHead>
                <TableHead>IP</TableHead>
                <TableHead>Created</TableHead>
                <TableHead>Last seen</TableHead>
                <TableHead className="w-24" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {sessions.map((s) => (
                <TableRow key={s.id}>
                  <TableCell title={s.userAgent}>
                    <span className="mr-2">{describeUserAgent(s.userAgent)}</span>
                    {s.current && <Badge variant="secondary">this device</Badge>}
                  </TableCell>
                  <TableCell>{s.ip}</TableCell>
                  <TableCell>{relative(s.createdAt)}</TableCell>
                  <TableCell>{relative(s.lastSeenAt)}</TableCell>
                  <TableCell className="text-right">
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={s.current || revoke.isPending}
                      onClick={() => revoke.mutate({ id: s.id })}
                    >
                      Revoke
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}
