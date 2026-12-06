import { ConnectError } from "@connectrpc/connect";
import { useForm } from "@tanstack/react-form";
import { CheckCircle2Icon, TriangleAlertIcon } from "lucide-react";
import { QRCodeSVG } from "qrcode.react";
import { useEffect, useState } from "react";
import { Link } from "react-router";
import { toast } from "sonner";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useInvalidateAccounts } from "@/hooks/use-accounts";
import { usePairing } from "@/hooks/use-pairing";
import { formatJid } from "@/lib/account";
import { type PairingState, remainingSeconds } from "@/lib/pairing";
import { validatePhone } from "@/lib/phone";

/** Returns the current time and updates it every `intervalMs`. */
function useNow(intervalMs: number): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(id);
  }, [intervalMs]);
  return now;
}

export function LinkAccount() {
  const { state, start, requestPairCode } = usePairing();
  const invalidate = useInvalidateAccounts();

  // The new account must show up in the lists.
  const paired = state.phase === "paired";
  useEffect(() => {
    if (paired) void invalidate();
  }, [paired, invalidate]);

  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-semibold">Link a WhatsApp account</h1>
      <Card className="max-w-xl">
        {state.phase === "paired" && <PairedView state={state} />}
        {(state.phase === "expired" ||
          state.phase === "unsupported" ||
          state.phase === "error") && <FailedView state={state} onRetry={start} />}
        {(state.phase === "idle" || state.phase === "starting" || state.phase === "waiting") && (
          <>
            <CardHeader>
              <CardTitle>Link as a companion device</CardTitle>
              <CardDescription>
                Choose one way. Both link the same way as WhatsApp Web. Passkeys are not supported.
              </CardDescription>
            </CardHeader>
            <CardContent>
              <Tabs defaultValue="qr">
                <TabsList>
                  <TabsTrigger value="qr">QR code</TabsTrigger>
                  <TabsTrigger value="phone">Phone number</TabsTrigger>
                </TabsList>
                <TabsContent value="qr" className="pt-4">
                  <QrTab state={state} />
                </TabsContent>
                <TabsContent value="phone" className="pt-4">
                  <PhoneTab state={state} requestPairCode={requestPairCode} />
                </TabsContent>
              </Tabs>
            </CardContent>
            <CardFooter>
              <Button variant="outline" asChild>
                <Link to="/accounts">Cancel</Link>
              </Button>
            </CardFooter>
          </>
        )}
      </Card>
    </div>
  );
}

function QrTab({ state }: { state: PairingState }) {
  const now = useNow(1000);
  const qr = state.qr;
  return (
    <div className="space-y-4">
      <div className="flex flex-col items-center gap-3">
        {qr ? (
          // The QR code needs a light background to be readable in dark mode.
          <div className="rounded-xl bg-white p-3" data-testid="qr-code">
            <QRCodeSVG value={qr.code} size={240} level="L" bgColor="#ffffff" fgColor="#000000" />
          </div>
        ) : (
          <Skeleton className="size-[264px] rounded-xl" />
        )}
        <p className="text-sm text-muted-foreground" aria-live="polite">
          {qr ? `A new code comes in ${remainingSeconds(qr, now)} s` : "Connecting to WhatsApp..."}
        </p>
      </div>
      <ol className="list-decimal space-y-1 pl-5 text-sm text-muted-foreground">
        <li>Open WhatsApp on your phone.</li>
        <li>Go to Settings, then Linked devices.</li>
        <li>Tap Link a device and scan this code.</li>
      </ol>
    </div>
  );
}

function PhoneTab({
  state,
  requestPairCode,
}: {
  state: PairingState;
  requestPairCode: (phone: string) => Promise<string>;
}) {
  const form = useForm({
    defaultValues: { phone: "" },
    onSubmit: async ({ value }) => {
      try {
        await requestPairCode(value.phone);
      } catch (err) {
        toast.error(ConnectError.from(err).rawMessage);
      }
    },
  });

  return (
    <div className="space-y-4">
      <form
        className="space-y-2"
        onSubmit={(e) => {
          e.preventDefault();
          e.stopPropagation();
          void form.handleSubmit();
        }}
      >
        <form.Field name="phone" validators={{ onSubmit: ({ value }) => validatePhone(value) }}>
          {(field) => (
            <div className="space-y-2">
              <Label htmlFor="phone">Phone number of the WhatsApp account</Label>
              <Input
                id="phone"
                type="tel"
                inputMode="tel"
                autoComplete="tel"
                placeholder="+49 151 1234 5678"
                value={field.state.value}
                onBlur={field.handleBlur}
                onChange={(e) => field.handleChange(e.target.value)}
              />
              <p className="text-sm text-muted-foreground">
                With country code, for example +49 for Germany.
              </p>
              {field.state.meta.errors.length > 0 && (
                <p className="text-sm text-destructive">{field.state.meta.errors.join(", ")}</p>
              )}
            </div>
          )}
        </form.Field>
        <form.Subscribe selector={(s) => s.isSubmitting}>
          {(submitting) => (
            <Button type="submit" disabled={submitting || !state.pairingId}>
              {state.pairCode ? "Get a new code" : "Get pair code"}
            </Button>
          )}
        </form.Subscribe>
      </form>

      {state.pairCode && (
        <div className="space-y-3">
          <div
            className="rounded-xl border bg-muted/40 py-4 text-center font-mono text-4xl font-semibold tracking-[0.3em]"
            data-testid="pair-code"
          >
            {state.pairCode}
          </div>
          <ol className="list-decimal space-y-1 pl-5 text-sm text-muted-foreground">
            <li>Open WhatsApp on your phone. A notification can appear too.</li>
            <li>Go to Settings, then Linked devices.</li>
            <li>Tap Link a device, then Link with phone number instead.</li>
            <li>Enter the code above.</li>
          </ol>
        </div>
      )}
    </div>
  );
}

function PairedView({ state }: { state: PairingState }) {
  const account = state.account;
  return (
    <>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <CheckCircle2Icon className="size-5 text-emerald-500" />
          Account linked
        </CardTitle>
        <CardDescription>
          {account
            ? `${account.pushName || "Your account"} (${formatJid(account.jid)}) is linked as a companion device.`
            : "Your account is linked."}
        </CardDescription>
      </CardHeader>
      <CardFooter className="flex gap-2">
        {account && (
          <Button asChild>
            <Link to={`/accounts/${account.id}/chats`}>Go to chats</Link>
          </Button>
        )}
        <Button variant="outline" asChild>
          <Link to="/accounts">All accounts</Link>
        </Button>
      </CardFooter>
    </>
  );
}

const failedTitle: Record<string, string> = {
  expired: "The codes expired",
  unsupported: "Not supported",
  error: "Linking failed",
};

function FailedView({ state, onRetry }: { state: PairingState; onRetry: () => void }) {
  const text =
    state.phase === "expired"
      ? "No code was scanned in time. Try again to get a new code."
      : (state.message ?? "Something went wrong.");
  return (
    <>
      <CardHeader>
        <CardTitle>
          <Alert variant={state.phase === "expired" ? "default" : "destructive"}>
            <TriangleAlertIcon />
            <AlertTitle>{failedTitle[state.phase]}</AlertTitle>
            <AlertDescription>{text}</AlertDescription>
          </Alert>
        </CardTitle>
      </CardHeader>
      <CardFooter className="flex gap-2">
        <Button onClick={onRetry}>Try again</Button>
        <Button variant="outline" asChild>
          <Link to="/accounts">Cancel</Link>
        </Button>
      </CardFooter>
    </>
  );
}
