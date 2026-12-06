import { create } from "@bufbuild/protobuf";
import { createClient } from "@connectrpc/connect";
import { useCallback, useEffect, useReducer, useRef } from "react";
import { AccountService, PairCodeSchema } from "@/gen/wabkp/v1/account_pb";
import { initialPairingState, pairingReducer, runPairing } from "@/lib/pairing";
import { transport } from "@/lib/rpc";

const client = createClient(AccountService, transport);

/**
 * Runs the pairing stream (AccountService.StartPairing) with the Connect client
 * directly. The stream is aborted when the component unmounts or when
 * `cancel` is called. The server then cancels the pairing and removes the
 * unused device.
 *
 * The stream starts one tick after mount. So React StrictMode, which mounts
 * twice in development, opens only one stream.
 */
export function usePairing() {
  const [state, dispatch] = useReducer(pairingReducer, initialPairingState);
  const abortRef = useRef<AbortController | null>(null);
  const pairingId = state.pairingId;

  const cancel = useCallback(() => {
    abortRef.current?.abort();
    abortRef.current = null;
  }, []);

  const start = useCallback(() => {
    abortRef.current?.abort();
    const ctrl = new AbortController();
    abortRef.current = ctrl;
    dispatch({ type: "start" });
    void runPairing(client.startPairing({}, { signal: ctrl.signal }), dispatch, ctrl.signal);
  }, []);

  useEffect(() => {
    const timer = setTimeout(start, 0);
    return () => {
      clearTimeout(timer);
      cancel();
    };
  }, [start, cancel]);

  /** Asks for a pair code. The code also arrives on the stream. Throws on error. */
  const requestPairCode = useCallback(
    async (phone: string) => {
      if (!pairingId) throw new Error("The pairing is not ready yet. Wait a moment and try again.");
      const res = await client.requestPairCode({ pairingId, phone });
      dispatch({
        type: "event",
        event: { case: "pairCode", value: create(PairCodeSchema, { code: res.code }) },
        now: Date.now(),
      });
      return res.code;
    },
    [pairingId],
  );

  return { state, start, cancel, requestPairCode };
}
