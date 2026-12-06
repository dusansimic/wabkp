import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "vitest";
import {
  AccountSchema,
  StartPairingResponseSchema,
  type StartPairingResponse,
} from "@/gen/wabkp/v1/account_pb";
import {
  initialPairingState,
  isFinished,
  pairingReducer,
  remainingSeconds,
  runPairing,
  type PairingAction,
  type PairingState,
} from "./pairing";

function msg(event: StartPairingResponse["event"]): StartPairingResponse {
  return create(StartPairingResponseSchema, { event });
}

function apply(actions: PairingAction[], from: PairingState = initialPairingState) {
  return actions.reduce(pairingReducer, from);
}

const ev = (event: StartPairingResponse["event"], now = 1000): PairingAction => ({
  type: "event",
  event,
  now,
});

describe("pairingReducer", () => {
  test("started gives the pairing id and the waiting phase", () => {
    const s = apply([
      { type: "start" },
      ev({ case: "started", value: { pairingId: "p1" } as never }),
    ]);
    expect(s.phase).toBe("waiting");
    expect(s.pairingId).toBe("p1");
  });

  test("a new QR code replaces the old one and keeps the pair code", () => {
    const s = apply([
      ev({ case: "started", value: { pairingId: "p1" } as never }),
      ev({ case: "qrCode", value: { code: "a", expiresInSeconds: 60 } as never }, 1000),
      ev({ case: "pairCode", value: { code: "ABCD-EFGH" } as never }),
      ev({ case: "qrCode", value: { code: "b", expiresInSeconds: 20 } as never }, 61000),
    ]);
    expect(s.qr).toEqual({ code: "b", expiresInSeconds: 20, receivedAt: 61000 });
    expect(s.pairCode).toBe("ABCD-EFGH");
    expect(s.pairingId).toBe("p1");
  });

  test.each([
    ["paired", { account: create(AccountSchema, { id: 7n }) }, "paired"],
    ["expired", {}, "expired"],
    ["unsupported", { reason: "passkey" }, "unsupported"],
    ["error", { message: "boom" }, "error"],
  ] as const)("final event %s", (kind, value, phase) => {
    const s = apply([
      ev({ case: "qrCode", value: { code: "a", expiresInSeconds: 60 } as never }),
      ev({ case: kind, value } as never),
    ]);
    expect(s.phase).toBe(phase);
    expect(s.qr).toBeUndefined();
    expect(isFinished(s.phase)).toBe(true);
  });

  test("a final state does not change any more", () => {
    const done = apply([ev({ case: "expired", value: {} as never })]);
    expect(
      apply(
        [
          ev({ case: "qrCode", value: { code: "x", expiresInSeconds: 5 } as never }),
          { type: "failed", message: "closed" },
        ],
        done,
      ),
    ).toBe(done);
  });

  test("failed ends a running pairing", () => {
    const s = apply([{ type: "start" }, { type: "failed", message: "closed" }]);
    expect(s).toMatchObject({ phase: "error", message: "closed" });
  });

  test("reset goes back to idle", () => {
    expect(apply([{ type: "start" }, { type: "reset" }])).toEqual(initialPairingState);
  });
});

describe("remainingSeconds", () => {
  const qr = { code: "a", expiresInSeconds: 60, receivedAt: 10_000 };
  test("counts down and stops at 0", () => {
    expect(remainingSeconds(qr, 10_000)).toBe(60);
    expect(remainingSeconds(qr, 10_500)).toBe(60);
    expect(remainingSeconds(qr, 40_000)).toBe(30);
    expect(remainingSeconds(qr, 200_000)).toBe(0);
  });
});

describe("runPairing", () => {
  async function* messages(items: StartPairingResponse[], fail?: Error) {
    for (const m of items) yield m;
    if (fail) throw fail;
  }

  test("sends all messages with the time (the closing failure is ignored by the reducer)", async () => {
    const actions: PairingAction[] = [];
    await runPairing(
      messages([
        msg({ case: "started", value: { pairingId: "p" } as never }),
        msg({ case: "expired", value: {} as never }),
      ]),
      (a) => actions.push(a),
      new AbortController().signal,
      () => 42,
    );
    expect(actions).toEqual([
      { type: "event", event: expect.objectContaining({ case: "started" }), now: 42 },
      { type: "event", event: expect.objectContaining({ case: "expired" }), now: 42 },
      { type: "failed", message: "The connection was closed." },
    ]);
    expect(actions.reduce(pairingReducer, initialPairingState).phase).toBe("expired");
  });

  test("a stream that ends without a final event is a failure", async () => {
    const actions: PairingAction[] = [];
    await runPairing(messages([]), (a) => actions.push(a), new AbortController().signal);
    expect(actions).toEqual([{ type: "failed", message: "The connection was closed." }]);
  });

  test("a stream error is a failure", async () => {
    const actions: PairingAction[] = [];
    await runPairing(
      messages([], new Error("network down")),
      (a) => actions.push(a),
      new AbortController().signal,
    );
    expect(actions).toEqual([{ type: "failed", message: "network down" }]);
  });

  test("an abort is silent", async () => {
    const actions: PairingAction[] = [];
    const ctrl = new AbortController();
    async function* aborted(): AsyncGenerator<StartPairingResponse> {
      ctrl.abort();
      throw new Error("aborted");
      yield msg({ case: undefined });
    }
    await runPairing(aborted(), (a) => actions.push(a), ctrl.signal);
    expect(actions).toEqual([]);
  });
});
