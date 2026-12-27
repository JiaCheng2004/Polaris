import type { Icon } from "@phosphor-icons/react";
import {
  Buildings,
  ChartLineUp,
  GaugeIcon,
  Key,
  ListChecks,
  PlayCircle,
  Pulse,
  StackSimple,
  UsersThree,
  Wallet,
} from "@phosphor-icons/react";

export interface NavItem {
  to: string;
  label: string;
  icon: Icon;
  group: "Observe" | "Manage" | "Tools";
  /** What the connection must have: a project, or the right to administer it. */
  needs?: "project" | "admin";
}

export const NAV: NavItem[] = [
  { to: "/overview", label: "Overview", icon: GaugeIcon, group: "Observe" },
  { to: "/usage", label: "Usage & Cost", icon: ChartLineUp, group: "Observe", needs: "admin" },
  { to: "/providers", label: "Providers", icon: Pulse, group: "Observe" },
  { to: "/models", label: "Models", icon: StackSimple, group: "Observe" },
  { to: "/audit", label: "Audit Log", icon: ListChecks, group: "Observe", needs: "admin" },
  { to: "/project", label: "Project", icon: Buildings, group: "Manage", needs: "project" },
  { to: "/service-accounts", label: "Service Accounts", icon: UsersThree, group: "Manage", needs: "admin" },
  { to: "/api-keys", label: "API Keys", icon: Key, group: "Manage", needs: "admin" },
  { to: "/budgets", label: "Hard Budgets", icon: Wallet, group: "Manage", needs: "admin" },
  { to: "/playground", label: "Playground", icon: PlayCircle, group: "Tools" },
];
