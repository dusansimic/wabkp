import { expect, test as base } from "@playwright/test";
import { Api } from "./api.ts";
import { Control, type Fixture, type LinkedAccount } from "./control.ts";

interface Fixtures {
  control: Control;
  api: Api;
  /** The data that the fake WhatsApp delivers as history. */
  fx: Fixture;
  /** A new linked account without history. Every test gets its own. */
  account: LinkedAccount;
  /** A new linked account whose history sync is delivered and stored. */
  synced: LinkedAccount;
  /** Runs before each test: clears the media modes and logs of the fake. */
  resetFake: void;
}

export const test = base.extend<Fixtures>({
  control: async ({ baseURL }, use) => {
    await use(new Control(baseURL ?? ""));
  },
  api: async ({ context }, use) => {
    await use(new Api(context.request));
  },
  fx: async ({ control }, use) => {
    await use(await control.fixture());
  },
  resetFake: [
    async ({ control }, use) => {
      await control.reset();
      await use();
      await control.reset();
    },
    { auto: true },
  ],
  account: async ({ control }, use) => {
    await use(await control.link());
  },
  synced: async ({ control, api, account, fx }, use) => {
    await control.historySync(account.account_id);
    // The history is stored before the call returns. The chats are listed at once.
    await expect
      .poll(async () => (await api.listChats(account.account_id)).length)
      .toBe(fx.chats.length);
    await use(account);
  },
});

export { expect };
