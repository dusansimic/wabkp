import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { expect, test } from "vitest";
import { AccountSchema, AccountStatus } from "@/gen/wabkp/v1/account_pb";
import { accountBanners } from "./banners";

const acct = (o: Parameters<typeof create<typeof AccountSchema>>[1]) =>
  create(AccountSchema, { id: 1n, jid: "4915112345678@s.whatsapp.net", pushName: "Phone", ...o });

test("healthy accounts have no banner", () => {
  expect(
    accountBanners([
      acct({ status: AccountStatus.CONNECTED }),
      acct({ id: 2n, status: AccountStatus.DISCONNECTED, statusDetail: "connecting" }),
    ]),
  ).toEqual([]);
});

test("client outdated wins over the status", () => {
  const b = accountBanners([
    acct({ status: AccountStatus.DISCONNECTED, statusDetail: "client_outdated" }),
  ]);
  expect(b).toHaveLength(1);
  expect(b[0]?.kind).toBe("client_outdated");
});

test("banned shows the end of the ban", () => {
  const until = new Date(2030, 0, 2, 3, 4);
  const b = accountBanners([
    acct({ status: AccountStatus.BANNED, bannedUntil: timestampFromDate(until) }),
    acct({ id: 2n, status: AccountStatus.BANNED }),
  ]);
  expect(b.map((x) => x.kind)).toEqual(["banned", "banned"]);
  expect(b[0]?.message).toContain("until");
  expect(b[1]?.message).not.toContain("until");
});

test("unlinked accounts get a banner with a unique key", () => {
  const b = accountBanners([
    acct({ status: AccountStatus.UNLINKED }),
    acct({ id: 2n, status: AccountStatus.UNLINKED }),
  ]);
  expect(new Set(b.map((x) => x.key)).size).toBe(2);
});
