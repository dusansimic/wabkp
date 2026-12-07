import { type ConnectRouter, type Transport, createRouterTransport } from "@connectrpc/connect";

// This file must not import lib/rpc: setup.ts loads it from the mock of that module.
// The transport that lib/rpc exports in tests (see setup.ts). It sends each
// call to the transport that `installBackend` installed.
let current: Transport | undefined;

function active(): Transport {
  if (!current) throw new Error("No fake backend: call installBackend() in the test.");
  return current;
}

export const delegatingTransport: Transport = {
  unary: (...args) => active().unary(...args),
  stream: (...args) => active().stream(...args),
};

/**
 * Installs a fake backend. `routes` registers the services, for example
 * `(r) => r.service(AuthService, { getMe: () => ({...}) })`.
 * A service that is not registered answers with "unimplemented".
 */
export function installBackend(routes: (router: ConnectRouter) => void) {
  current = createRouterTransport(routes);
}

/** Removes the fake backend. (setup.ts also clears the query cache.) */
export function resetBackend() {
  current = undefined;
}
