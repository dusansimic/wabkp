import { Outlet, useLoaderData } from "react-router";
import { AccountBanners } from "@/components/account-banners";
import { AppSidebar } from "@/components/app-sidebar";
import { Separator } from "@/components/ui/separator";
import { SidebarInset, SidebarProvider, SidebarTrigger } from "@/components/ui/sidebar";
import type { fetchMe } from "@/lib/session";

export type Me = NonNullable<Awaited<ReturnType<typeof fetchMe>>>;

export function AppLayout() {
  const me = useLoaderData<Me>();
  return (
    <SidebarProvider>
      <AppSidebar username={me.user?.username ?? ""} />
      <SidebarInset>
        <header className="flex h-12 items-center gap-2 border-b px-4">
          <SidebarTrigger />
          <Separator orientation="vertical" className="h-4" />
        </header>
        <AccountBanners />
        <main className="flex-1 p-6">
          <Outlet />
        </main>
      </SidebarInset>
    </SidebarProvider>
  );
}
