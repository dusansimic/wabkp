import type { APIRequestContext } from "@playwright/test";

// Connect protocol, JSON encoding. int64 values are strings in JSON.

async function rpc<T>(request: APIRequestContext, method: string, body: object = {}): Promise<T> {
  const res = await request.post(`/wabkp.v1.${method}`, {
    data: body,
    headers: { "Connect-Protocol-Version": "1" },
  });
  const text = await res.text();
  if (!res.ok()) throw new Error(`${method}: ${res.status()} ${text}`);
  return JSON.parse(text) as T;
}

export interface Chat {
  id: string;
  accountId: string;
  jid: string;
  name: string;
  jobState?: number;
}

export interface Job {
  id: string;
  chatId: string;
  chatName: string;
  state: string;
  paused?: boolean;
}

export interface Account {
  id: string;
  jid: string;
  pushName: string;
  status: string;
  historyProgress?: number;
}

/** Thin typed wrappers around the calls that tests use for set up and checks. */
export class Api {
  readonly request: APIRequestContext;

  constructor(request: APIRequestContext) {
    this.request = request;
  }

  async listAccounts(): Promise<Account[]> {
    return (
      (await rpc<{ accounts?: Account[] }>(this.request, "AccountService/ListAccounts")).accounts ??
      []
    );
  }

  async getAccount(id: number): Promise<Account> {
    return (
      await rpc<{ account: Account }>(this.request, "AccountService/GetAccount", { id: String(id) })
    ).account;
  }

  async listChats(accountId: number): Promise<Chat[]> {
    const res = await rpc<{ chats?: Chat[] }>(this.request, "ChatService/ListChats", {
      accountId: String(accountId),
      pageSize: 100,
    });
    return res.chats ?? [];
  }

  /** The chat of the account with this name. */
  async chatByName(accountId: number, name: string): Promise<Chat> {
    const chat = (await this.listChats(accountId)).find((c) => c.name === name);
    if (!chat) throw new Error(`no chat named "${name}" in account ${accountId}`);
    return chat;
  }

  async createJobs(
    chatIds: string[],
    config: { mode: "JOB_MODE_CONTINUOUS" | "JOB_MODE_SNAPSHOT"; kinds: string[] },
  ): Promise<Job[]> {
    const res = await rpc<{ jobs?: Job[] }>(this.request, "BackupService/CreateJobs", {
      chatIds,
      config,
    });
    return res.jobs ?? [];
  }

  async listJobs(accountId = 0): Promise<Job[]> {
    return (
      (
        await rpc<{ jobs?: Job[] }>(this.request, "BackupService/ListJobs", {
          accountId: String(accountId),
        })
      ).jobs ?? []
    );
  }

  async storageStats(accountId = 0): Promise<{
    sealedMessages?: string;
    messageRawBytes?: string;
    messageStoredBytes?: string;
    media?: { kind: string; storedCount: string; storedBytes: string }[];
    mediaStateCounts?: Record<string, string>;
  }> {
    return rpc(this.request, "SystemService/GetStorageStats", { accountId: String(accountId) });
  }
}
