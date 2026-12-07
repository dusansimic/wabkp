import { createBrowserRouter } from "react-router";
import { appRoutes } from "@/app-routes";
import { loginPath } from "@/lib/auth";
import { queryClient, setUnauthenticatedHandler } from "@/lib/rpc";

export const router = createBrowserRouter(appRoutes);

// Any call that fails with Unauthenticated sends the user to the login page.
setUnauthenticatedHandler(() => {
  const { pathname, search } = window.location;
  if (pathname === "/login") return;
  queryClient.clear();
  void router.navigate(loginPath(pathname + search), { replace: true });
});
