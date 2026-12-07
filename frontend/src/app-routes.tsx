import { type RouteObject, redirect } from "react-router";
import { AppLayout } from "@/components/app-layout";
import { loginPath, safeNext } from "@/lib/auth";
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

/** The route table. It is separate from the browser router, so tests can use it. */
export const appRoutes: RouteObject[] = [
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
];
