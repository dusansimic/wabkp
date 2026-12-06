import { expect, test } from "vitest";
import { navItems } from "./nav";

test("navigation has the planned entries", () => {
  expect(navItems.map((i) => i.title)).toEqual([
    "Overview",
    "Accounts",
    "Jobs",
    "Exports",
    "Settings",
  ]);
});
