import {
  ArchiveIcon,
  BriefcaseIcon,
  LayoutDashboardIcon,
  SettingsIcon,
  SmartphoneIcon,
} from "lucide-react";

export const navItems = [
  { title: "Overview", to: "/", icon: LayoutDashboardIcon, end: true },
  { title: "Accounts", to: "/accounts", icon: SmartphoneIcon, end: false },
  { title: "Jobs", to: "/jobs", icon: BriefcaseIcon, end: false },
  { title: "Exports", to: "/exports", icon: ArchiveIcon, end: false },
  { title: "Settings", to: "/settings", icon: SettingsIcon, end: false },
] as const;
