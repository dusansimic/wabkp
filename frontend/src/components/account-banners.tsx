import { useQuery } from "@connectrpc/connect-query";
import { TriangleAlertIcon } from "lucide-react";
import { Link } from "react-router";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { AccountService } from "@/gen/wabkp/v1/account_pb";
import { accountBanners } from "@/lib/banners";

/** How often the banners check the accounts. */
const BANNER_POLL_MS = 60_000;

/** Global warnings above the page: outdated client, banned or unlinked accounts. */
export function AccountBanners() {
  const { data } = useQuery(
    AccountService.method.listAccounts,
    {},
    { refetchInterval: BANNER_POLL_MS },
  );
  const banners = accountBanners(data?.accounts ?? []);
  if (banners.length === 0) return null;
  return (
    <div className="flex flex-col gap-2 border-b p-4 pb-2" data-testid="account-banners">
      {banners.map((b) => (
        <Alert key={b.key} variant="destructive" data-testid={`banner-${b.kind}`}>
          <TriangleAlertIcon />
          <AlertTitle>{b.title}</AlertTitle>
          <AlertDescription>
            {b.message}{" "}
            <Link to="/accounts" className="underline">
              Open accounts
            </Link>
          </AlertDescription>
        </Alert>
      ))}
    </div>
  );
}
