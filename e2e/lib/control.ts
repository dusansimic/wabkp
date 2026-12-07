// Client of the test-control API of the fake WhatsApp (backend/internal/e2e).
// Every call throws on an HTTP error, with the message of the server.

export interface FixtureMedia {
  name: string;
  kind: string;
  mime: string;
  file_name?: string;
  direct_path: string;
  size: number;
  sha256: string;
}

export interface FixtureMessage {
  id: string;
  chat: string;
  from_me: boolean;
  sender: string;
  push_name?: string;
  kind:
    "text" | "image" | "video" | "voice" | "document" | "sticker" | "reaction" | "edit" | "revoke";
  time: string;
  text?: string;
  target?: string;
  reply_to?: string;
  media?: FixtureMedia;
}

export interface FixtureChat {
  jid: string;
  name: string;
  group: boolean;
  chunk: number;
  messages: FixtureMessage[];
}

export interface Fixture {
  chats: FixtureChat[];
  people: { jid: string; name: string }[];
}

export interface LinkedAccount {
  account_id: number;
  jid: string;
  push_name: string;
}

export interface DownloadLog {
  direct_path: string;
  ok: boolean;
  error?: string;
}

export class Control {
  readonly base: string;

  constructor(baseURL: string) {
    this.base = `${baseURL}/__e2e`;
  }

  private async call<T>(method: "GET" | "POST", path: string, body?: unknown): Promise<T> {
    const res = await fetch(`${this.base}${path}`, {
      method,
      headers: body === undefined ? undefined : { "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await res.text();
    if (!res.ok) throw new HttpError(res.status, `${method} ${path}: ${res.status} ${text}`);
    return JSON.parse(text) as T;
  }

  fixture(): Promise<Fixture> {
    return this.call("GET", "/fixture");
  }

  /** Starts and completes a pairing on the server. Retries while the pairing slot is busy. */
  async link(opts: { number?: string; push_name?: string } = {}): Promise<LinkedAccount> {
    const deadline = Date.now() + 15_000;
    for (;;) {
      try {
        return await this.call("POST", "/accounts/link", opts);
      } catch (err) {
        if (!(err instanceof HttpError) || err.status !== 409 || Date.now() > deadline) throw err;
        await new Promise((r) => setTimeout(r, 250));
      }
    }
  }

  /** Completes the pairing that the UI started (QR code or pair code). */
  completePairing(opts: { number?: string; push_name?: string } = {}): Promise<LinkedAccount> {
    return this.call("POST", "/pairing/complete", opts);
  }

  /** Delivers the history of the fixture (two chunks, the last has progress 100). */
  async historySync(accountId: number): Promise<void> {
    await this.call("POST", `/accounts/${accountId}/history-sync`, {});
  }

  async liveMessage(
    accountId: number,
    msg: {
      chat: string;
      text: string;
      sender?: string;
      push_name?: string;
      from_me?: boolean;
      media?: string;
      id?: string;
    },
  ): Promise<{ id: string }> {
    return this.call("POST", `/accounts/${accountId}/live-message`, msg);
  }

  /** Sets how the download of a fixture file ends: ok, expired (HTTP 410) or error. */
  async mediaMode(name: string, mode: "ok" | "expired" | "error"): Promise<void> {
    await this.call("POST", "/media/mode", { name, mode });
  }

  /** The phone answers a media retry request. */
  async mediaRetry(
    accountId: number,
    chat: string,
    messageId: string,
    result: "success" | "not_found",
  ): Promise<void> {
    await this.call("POST", `/accounts/${accountId}/media-retry`, {
      chat,
      message_id: messageId,
      result,
    });
  }

  /** The phone removes the linked device. */
  async logout(accountId: number): Promise<void> {
    await this.call("POST", `/accounts/${accountId}/logout`, {});
  }

  async temporaryBan(accountId: number, seconds = 3600): Promise<void> {
    await this.call("POST", `/accounts/${accountId}/temporary-ban`, { seconds });
  }

  async downloads(): Promise<DownloadLog[]> {
    return (
      (await this.call<{ downloads: DownloadLog[] | null }>("GET", "/downloads")).downloads ?? []
    );
  }

  async retries(): Promise<{ message_id: string; chat: string }[]> {
    return (
      (
        await this.call<{ retries: { message_id: string; chat: string }[] | null }>(
          "GET",
          "/retries",
        )
      ).retries ?? []
    );
  }

  /** Clears the download and retry logs and sets all files back to "ok". */
  async reset(): Promise<void> {
    await this.call("POST", "/reset", {});
  }
}

export class HttpError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}
