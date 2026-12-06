import { createConnectTransport } from "@connectrpc/connect-web";
import { QueryClient } from "@tanstack/react-query";

// Same origin. In dev, Vite proxies /wabkp.v1.* to the backend.
export const transport = createConnectTransport({ baseUrl: window.location.origin });

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: { refetchOnWindowFocus: false, retry: 1 },
  },
});
