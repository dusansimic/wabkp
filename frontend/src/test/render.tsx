import { TransportProvider } from "@connectrpc/connect-query";
import { QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactElement } from "react";
import { type RouteObject, RouterProvider, createMemoryRouter } from "react-router";
import { Toaster } from "@/components/ui/sonner";
import { TooltipProvider } from "@/components/ui/tooltip";
import { queryClient, transport } from "@/lib/rpc";

queryClient.setDefaultOptions({ queries: { retry: false, refetchOnWindowFocus: false } });

/** Renders routes in a memory router with the same providers as main.tsx. */
export function renderRoutes(routes: RouteObject[], path = "/") {
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  const user = userEvent.setup();
  const view = render(
    <TransportProvider transport={transport}>
      <QueryClientProvider client={queryClient}>
        <TooltipProvider>
          <RouterProvider router={router} />
          <Toaster />
        </TooltipProvider>
      </QueryClientProvider>
    </TransportProvider>,
  );
  return { router, user, ...view };
}

/** Renders one element on one path. Other paths show their own path as text. */
export function renderAt(element: ReactElement, opts: { route?: string; path?: string } = {}) {
  const route = opts.route ?? "/";
  return renderRoutes(
    [
      { path: route, element },
      { path: "*", element: <div data-testid="elsewhere">elsewhere</div> },
    ],
    opts.path ?? route,
  );
}

/** Where the memory router is now: path and query string. */
export function where(router: ReturnType<typeof renderRoutes>["router"]): string {
  const { pathname, search } = router.state.location;
  return pathname + search;
}
