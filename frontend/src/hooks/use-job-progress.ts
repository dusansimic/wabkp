import { createClient } from "@connectrpc/connect";
import { useEffect, useState } from "react";
import { BackupService, type JobWithProgress } from "@/gen/wabkp/v1/backup_pb";
import { reconnectDelayMs } from "@/lib/jobs";
import { transport } from "@/lib/rpc";

const client = createClient(BackupService, transport);

export interface JobProgressState {
  /** The last list from the server. Undefined until the first push. */
  jobs: JobWithProgress[] | undefined;
  /** True while the stream is closed and the hook tries again. */
  reconnecting: boolean;
}

/**
 * Watches all jobs of one account (BackupService.WatchProgress). Use 0n for all
 * accounts. The server pushes the full list about every 2 seconds. If the
 * stream breaks, the hook opens it again with a growing delay. The stream is
 * aborted when the component unmounts.
 */
export function useJobProgress(accountId: bigint): JobProgressState {
  const [state, setState] = useState<JobProgressState>({ jobs: undefined, reconnecting: false });

  useEffect(() => {
    const ctrl = new AbortController();
    let attempt = 0;

    async function loop() {
      while (!ctrl.signal.aborted) {
        try {
          for await (const msg of client.watchProgress({ accountId }, { signal: ctrl.signal })) {
            attempt = 0;
            setState({ jobs: msg.jobs, reconnecting: false });
          }
        } catch {
          if (ctrl.signal.aborted) return;
        }
        if (ctrl.signal.aborted) return;
        setState((s) => ({ ...s, reconnecting: true }));
        await new Promise((r) => setTimeout(r, reconnectDelayMs(attempt++)));
      }
    }

    // One tick of delay, so React StrictMode opens only one stream.
    const timer = setTimeout(() => void loop(), 0);
    return () => {
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [accountId]);

  return state;
}
