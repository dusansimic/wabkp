import { createBrowserRouter } from "react-router";
import { AppLayout } from "@/components/app-layout";
import { Placeholder } from "@/routes/placeholder";
import { Overview } from "@/routes/overview";

export const router = createBrowserRouter([
  {
    path: "/",
    element: <AppLayout />,
    children: [
      { index: true, element: <Overview /> },
      { path: "accounts", element: <Placeholder title="Accounts" phase="P2" /> },
      { path: "jobs", element: <Placeholder title="Jobs" phase="P5" /> },
      { path: "exports", element: <Placeholder title="Exports" phase="P6" /> },
      { path: "settings", element: <Placeholder title="Settings" phase="P1" /> },
      { path: "*", element: <Placeholder title="Not found" /> },
    ],
  },
]);
