import type { Account, StartPairingResponse } from "@/gen/wabkp/v1/account_pb";

/** The `event` oneof of one stream message. */
export type PairingEvent = StartPairingResponse["event"];

export type PairingPhase =
  /** No pairing started yet. */
  | "idle"
  /** The call is made, the first message did not arrive. */
  | "starting"
  /** The server waits for the phone. QR codes arrive. */
  | "waiting"
  | "paired"
  /** All QR codes ran out. The user must try again. */
  | "expired"
  /** WhatsApp wants something wabkp cannot do (passkey). */
  | "unsupported"
  | "error";

export interface QrState {
  code: string;
  expiresInSeconds: number;
  /** Time (ms since epoch) when the code arrived. */
  receivedAt: number;
}

export interface PairingState {
  phase: PairingPhase;
  /** ID for RequestPairCode. */
  pairingId?: string;
  qr?: QrState;
  /** Code for "link with phone number", for example ABCD-EFGH. */
  pairCode?: string;
  account?: Account;
  /** Reason or error text for the phases "unsupported" and "error". */
  message?: string;
}

export const initialPairingState: PairingState = { phase: "idle" };

export type PairingAction =
  | { type: "start" }
  | { type: "event"; event: PairingEvent; now: number }
  /** The stream ended or failed without a final event. */
  | { type: "failed"; message: string }
  | { type: "reset" };

/** True for the phases that end a pairing. */
export function isFinished(phase: PairingPhase): boolean {
  return phase === "paired" || phase === "expired" || phase === "unsupported" || phase === "error";
}

export function pairingReducer(state: PairingState, action: PairingAction): PairingState {
  switch (action.type) {
    case "start":
      return { phase: "starting" };
    case "reset":
      return initialPairingState;
    case "failed":
      // A final state stays as it is. The stream closes after it.
      if (isFinished(state.phase)) return state;
      return { ...state, phase: "error", message: action.message };
    case "event": {
      if (isFinished(state.phase)) return state;
      const ev = action.event;
      switch (ev.case) {
        case "started":
          return { ...state, phase: "waiting", pairingId: ev.value.pairingId };
        case "qrCode":
          return {
            ...state,
            phase: "waiting",
            qr: {
              code: ev.value.code,
              expiresInSeconds: ev.value.expiresInSeconds,
              receivedAt: action.now,
            },
          };
        case "pairCode":
          return { ...state, pairCode: ev.value.code };
        case "paired":
          return { ...state, phase: "paired", account: ev.value.account, qr: undefined };
        case "expired":
          return { ...state, phase: "expired", qr: undefined };
        case "unsupported":
          return { ...state, phase: "unsupported", message: ev.value.reason, qr: undefined };
        case "error":
          return { ...state, phase: "error", message: ev.value.message, qr: undefined };
        default:
          return state;
      }
    }
  }
}

/** Seconds left for a QR code. Never below 0. */
export function remainingSeconds(qr: QrState, now: number): number {
  return Math.max(0, Math.ceil(qr.expiresInSeconds - (now - qr.receivedAt) / 1000));
}

/**
 * Reads the pairing stream until it ends and sends every message to dispatch.
 * Aborting is not an error: the caller does that on purpose.
 */
export async function runPairing(
  stream: AsyncIterable<StartPairingResponse>,
  dispatch: (action: PairingAction) => void,
  signal: AbortSignal,
  now: () => number = Date.now,
): Promise<void> {
  try {
    for await (const msg of stream) {
      if (signal.aborted) return;
      dispatch({ type: "event", event: msg.event, now: now() });
    }
    if (!signal.aborted) dispatch({ type: "failed", message: "The connection was closed." });
  } catch (err) {
    if (signal.aborted) return;
    dispatch({
      type: "failed",
      message: err instanceof Error ? err.message : "The connection failed.",
    });
  }
}
