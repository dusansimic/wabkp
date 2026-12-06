import { useMutation } from "@connectrpc/connect-query";
import { LogOutIcon } from "lucide-react";
import { Link, useLocation, useNavigate } from "react-router";
import { toast } from "sonner";
import { navItems } from "@/components/nav";
import { Button } from "@/components/ui/button";
import { AuthService } from "@/gen/wabkp/v1/auth_pb";
import { clearSession } from "@/lib/session";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";

export function AppSidebar({ username }: { username: string }) {
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const logout = useMutation(AuthService.method.logout, {
    onSuccess: async () => {
      clearSession();
      await navigate("/login", { replace: true });
    },
    onError: (err) => toast.error(`Logout failed: ${err.rawMessage}`),
  });
  return (
    <Sidebar>
      <SidebarHeader>
        <div className="px-2 py-1 text-lg font-semibold">wabkp</div>
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupContent>
            <SidebarMenu>
              {navItems.map((item) => {
                const active = item.end ? pathname === item.to : pathname.startsWith(item.to);
                return (
                  <SidebarMenuItem key={item.to}>
                    <SidebarMenuButton asChild isActive={active}>
                      <Link to={item.to}>
                        <item.icon />
                        <span>{item.title}</span>
                      </Link>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                );
              })}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>
      <SidebarFooter>
        <div className="flex items-center justify-between gap-2 px-2 py-1">
          <span className="truncate text-sm" title={username} data-testid="username">
            {username}
          </span>
          <Button
            variant="ghost"
            size="icon"
            aria-label="Log out"
            title="Log out"
            disabled={logout.isPending}
            onClick={() => logout.mutate({})}
          >
            <LogOutIcon />
          </Button>
        </div>
      </SidebarFooter>
    </Sidebar>
  );
}
