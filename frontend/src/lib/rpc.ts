import { Code, ConnectError, type Interceptor } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { QueryClient } from "@tanstack/react-query";

let onUnauthenticated: (() => void) | undefined;

/** Sets the function that runs when any call fails because the session is gone. */
export function setUnauthenticatedHandler(fn: () => void) {
  onUnauthenticated = fn;
}

// Login (wrong password) and GetMe (used by the route guard) are also
// "unauthenticated" in normal use. The login form and the route loaders handle
// those errors themselves, so they must not trigger this redirect.
const selfHandled = new Set(["Login", "GetMe"]);
const unauthenticatedInterceptor: Interceptor = (next) => async (req) => {
  try {
    return await next(req);
  } catch (err) {
    if (
      ConnectError.from(err).code === Code.Unauthenticated &&
      !(req.service.typeName === "wabkp.v1.AuthService" && selfHandled.has(req.method.name))
    ) {
      onUnauthenticated?.();
    }
    throw err;
  }
};

// Same origin. In dev, Vite proxies /wabkp.v1.* to the backend.
// The session cookie is sent with every call.
export const transport = createConnectTransport({
  baseUrl: window.location.origin,
  interceptors: [unauthenticatedInterceptor],
  fetch: (input, init) => fetch(input, { ...init, credentials: "include" }),
});

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      refetchOnWindowFocus: false,
      // Do not retry when the session is gone or the server rejects the call.
      retry: (count, err) => {
        const code = ConnectError.from(err).code;
        return count < 1 && code !== Code.Unauthenticated && code !== Code.PermissionDenied;
      },
    },
  },
});
