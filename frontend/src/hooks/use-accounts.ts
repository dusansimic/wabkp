import { createConnectQueryKey, useQuery } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback } from "react";
import { AccountService } from "@/gen/wabkp/v1/account_pb";

/** The account list. It refreshes every few seconds, so status changes show up. */
export function useAccounts() {
  return useQuery(AccountService.method.listAccounts, {}, { refetchInterval: 5000 });
}

/** Returns a function that reloads the account list. */
export function useInvalidateAccounts() {
  const queryClient = useQueryClient();
  return useCallback(
    () =>
      queryClient.invalidateQueries({
        queryKey: createConnectQueryKey({
          schema: AccountService.method.listAccounts,
          cardinality: undefined,
        }),
      }),
    [queryClient],
  );
}
