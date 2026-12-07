import { createHash } from "node:crypto";
import { strFromU8 } from "fflate";
import { ALL_KINDS, exportAndDownload } from "../lib/exports.ts";
import { expect, test } from "../lib/test.ts";
import { jobState } from "../lib/ui.ts";

const sha256 = (data: Uint8Array) => createHash("sha256").update(data).digest("hex");

test("a chat is exported as HTML, JSON and TXT ZIP files", async ({ page, api, synced, fx }) => {
  const alice = fx.chats.find((c) => c.name === "Alice Example")!;
  const chat = await api.chatByName(synced.account_id, alice.name);
  await api.createJobs([chat.id], { mode: "JOB_MODE_SNAPSHOT", kinds: ALL_KINDS });
  await page.goto("/jobs");
  await expect(jobState(page, synced.push_name, alice.name)).toHaveText("Done", {
    timeout: 60_000,
  });

  const files = alice.messages.filter((m) => m.media).map((m) => m.media!);
  expect(files).toHaveLength(5);

  // All three ZIP files share one layout: README.txt, chats/{chat}/..., media/{xx}/{sha256}.{ext}.
  const checkCommon = (zip: Record<string, Uint8Array>) => {
    expect(Object.keys(zip)).toContain("README.txt");
    for (const f of files) {
      const entry = Object.entries(zip).find(([name]) =>
        name.startsWith(`media/${f.sha256.slice(0, 2)}/${f.sha256}`),
      );
      expect(entry, `media file ${f.name} is in the ZIP`).toBeDefined();
      expect(sha256(entry![1]), `content of ${f.name}`).toBe(f.sha256);
    }
    expect(Object.keys(zip).filter((n) => n.startsWith("media/") && !n.endsWith("/"))).toHaveLength(
      files.length,
    );
  };

  await test.step("HTML", async () => {
    const zip = await exportAndDownload(page, synced.account_id, alice.name, "HTML");
    checkCommon(zip);
    const names = Object.keys(zip);
    expect(names).toContain("index.html");
    const month = names.find((n) => /^chats\/[^/]+\/2025-03\.html$/.test(n));
    expect(month, "monthly page").toBeDefined();
    expect(strFromU8(zip["index.html"]!)).toContain("Alice Example");
    const html = strFromU8(zip[month!]!);
    expect(html).toContain("Hello from Alice");
    expect(html).toContain("Sunset at the lake");
    expect(html).toContain("Draft without a typo");
    // The edited message shows the last text. The first text is kept under "Earlier versions".
    expect(html).toContain('<div class="text">Draft without a typo</div>');
    expect(html).toContain("Earlier versions");
    expect(html).toContain("../../media/"); // media links are relative
    expect(names.some((n) => n.endsWith(".json") || n.endsWith("chat.txt"))).toBe(false);
  });

  await test.step("JSON", async () => {
    const zip = await exportAndDownload(page, synced.account_id, alice.name, "JSON");
    checkCommon(zip);
    const names = Object.keys(zip);
    const messagesPath = names.find((n) => /^chats\/[^/]+\/messages\.json$/.test(n));
    const chatPath = names.find((n) => /^chats\/[^/]+\/chat\.json$/.test(n));
    expect(messagesPath).toBeDefined();
    expect(chatPath).toBeDefined();
    const chatJson = JSON.parse(strFromU8(zip[chatPath!]!)) as { name?: string };
    expect(chatJson.name).toBe("Alice Example");

    interface Msg {
      id: string;
      ts: string;
      sender: { name: string; from_me: boolean };
      kind: string;
      text?: string;
      media?: { file: string; available: boolean; sha256: string };
      reply_to?: { id: string; text?: string };
    }
    const messages = JSON.parse(strFromU8(zip[messagesPath!]!)) as Msg[];
    // Reactions, edits and deletes are merged into the messages they belong to.
    expect(messages.map((m) => m.id)).toEqual(
      alice.messages
        .filter((m) => !["reaction", "edit", "revoke"].includes(m.kind))
        .map((m) => m.id),
    );
    const byId = new Map(messages.map((m) => [m.id, m]));
    const first = byId.get(alice.messages[0]!.id)!;
    expect(first.text).toBe("Hello from Alice");
    expect(first.kind).toBe("text");
    expect(first.ts).toMatch(/^2025-03-01T09:00:00/);
    expect(first.sender.name).toBe("Alice Example");
    expect(byId.get(alice.messages[1]!.id)!.sender).toMatchObject({ from_me: true, name: "You" });
    expect(byId.get(alice.messages[3]!.id)!.reply_to?.id).toBe(alice.messages[2]!.id);
    expect(byId.get(alice.messages[5]!.id)!.text).toBe("Draft without a typo");
    const sunset = byId.get(alice.messages[4]!.id)!;
    expect(sunset.media).toMatchObject({ available: true, sha256: files[0]!.sha256 });
    expect(zip[sunset.media!.file], "the file of the message is in the ZIP").toBeDefined();
  });

  await test.step("TXT", async () => {
    const zip = await exportAndDownload(page, synced.account_id, alice.name, "TXT");
    checkCommon(zip);
    const txtPath = Object.keys(zip).find((n) => /^chats\/[^/]+\/chat\.txt$/.test(n));
    expect(txtPath).toBeDefined();
    const lines = strFromU8(zip[txtPath!]!).split("\n");
    // [DD/MM/YYYY, HH:MM:SS] Name: text (times in the time zone of the browser, UTC here)
    expect(lines).toContain("[01/03/2025, 09:00:00] Alice Example: Hello from Alice");
    expect(lines).toContain("[01/03/2025, 09:01:00] You: Hi Alice, how are you?");
    expect(
      lines.some((l) => l.startsWith("[01/03/2025, 09:04:00] Alice Example: <attached: media/")),
    ).toBe(true);
    expect(lines).toContain("[01/03/2025, 09:05:00] Alice Example: Draft without a typo");
  });
});
