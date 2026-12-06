import { createBrowserRouter, redirect } from "react-router";
import { AppLayout } from "@/components/app-layout";
import { loginPath, safeNext } from "@/lib/auth";
import { queryClient, setUnauthenticatedHandler } from "@/lib/rpc";
import { fetchMe } from "@/lib/session";
import { Accounts } from "@/routes/accounts";
import { ChatViewer } from "@/routes/chat-viewer";
import { Chats } from "@/routes/chats";
import { Exports } from "@/routes/exports";
import { LinkAccount } from "@/routes/link-account";
import { Login } from "@/routes/login";
import { Overview } from "@/routes/overview";
import { Jobs } from "@/routes/jobs";
import { Placeholder } from "@/routes/placeholder";
import { Settings } from "@/routes/settings";

export const router = createBrowserRouter([
  {
    path: "/login",
    element: <Login />,
    // A user with a valid session does not need the login page.
    loader: async ({ request }) => {
      if (await fetchMe()) {
        throw redirect(safeNext(new URL(request.url).searchParams.get("next")));
      }
      return null;
    },
  },
  {
    path: "/",
    element: <AppLayout />,
    // Auth guard: every route below needs a session.
    loader: async ({ request }) => {
      const me = await fetchMe();
      if (!me) {
        const url = new URL(request.url);
        throw redirect(loginPath(url.pathname + url.search));
      }
      return me;
    },
    children: [
      { index: true, element: <Overview /> },
      { path: "accounts", element: <Accounts /> },
      { path: "accounts/new", element: <LinkAccount /> },
      { path: "accounts/:id/chats", element: <Chats /> },
      { path: "chats/:id", element: <ChatViewer /> },
      { path: "jobs", element: <Jobs /> },
      { path: "exports", element: <Exports /> },
      { path: "settings", element: <Settings /> },
      { path: "*", element: <Placeholder title="Not found" /> },
    ],
  },
]);

// Any call that fails with Unauthenticated sends the user to the login page.
setUnauthenticatedHandler(() => {
  const { pathname, search } = window.location;
  if (pathname === "/login") return;
  queryClient.clear();
  void router.navigate(loginPath(pathname + search), { replace: true });
});
