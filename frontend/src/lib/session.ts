import { createQueryOptions } from "@connectrpc/connect-query";
import { Code, ConnectError } from "@connectrpc/connect";
import { AuthService } from "@/gen/wabkp/v1/auth_pb";
import { queryClient, transport } from "@/lib/rpc";

/**
 * Loads the current user (cached for 30 seconds).
 * Returns null if there is no valid session. Other errors are thrown.
 */
export async function fetchMe() {
  try {
    return await queryClient.fetchQuery({
      ...createQueryOptions(AuthService.method.getMe, {}, { transport }),
      staleTime: 30_000,
    });
  } catch (err) {
    if (ConnectError.from(err).code === Code.Unauthenticated) return null;
    throw err;
  }
}

/** Forgets all cached server data. Call this on logout. */
export function clearSession() {
  queryClient.clear();
}
