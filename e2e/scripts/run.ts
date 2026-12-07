// Runs the e2e tests against a fresh, isolated wabkp server.
//
// What it does:
//   1. creates a new Postgres database and a new Garage bucket for this run,
//   2. starts backend/bin/wabkp-e2e (built with the "e2e" tag) on E2E_PORT,
//   3. runs Playwright (mode "test") or waits for a signal (mode "serve"),
//   4. stops the server and removes the database and the bucket.
//
// Usage (through mise): mise run test:e2e [-- playwright args]
// Needs the Postgres and Garage daemons (mise starts them for the task).
import { type ChildProcess, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { closeSync, mkdirSync, openSync, rmSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { AwsClient } from "aws4fetch";
import pg from "pg";

const here = dirname(fileURLToPath(import.meta.url));
const e2eDir = resolve(here, "..");
const repoDir = resolve(e2eDir, "..");
const outputDir = join(e2eDir, ".output");

const ADMIN_USER = "admin";
const ADMIN_PASSWORD = "e2e-password-123";

function need(name: string): string {
  const v = process.env[name];
  if (!v) throw new Error(`${name} is not set. Run this through mise: mise run test:e2e`);
  return v;
}

const log = (msg: string) => console.log(`[e2e] ${msg}`);

interface Env {
  baseDatabaseURL: string;
  s3Endpoint: string;
  s3Region: string;
  accessKeyId: string;
  secretAccessKey: string;
  garageAdmin: string;
  garageToken: string;
  port: string;
}

function readEnv(): Env {
  return {
    baseDatabaseURL: need("WABKP_DATABASE_URL"),
    s3Endpoint: need("WABKP_S3_ENDPOINT"),
    s3Region: process.env.WABKP_S3_REGION ?? "garage",
    accessKeyId: need("WABKP_S3_ACCESS_KEY_ID"),
    secretAccessKey: need("WABKP_S3_SECRET_ACCESS_KEY"),
    garageAdmin: `http://127.0.0.1:${need("GARAGE_ADMIN_PORT")}`,
    garageToken: process.env.E2E_GARAGE_ADMIN_TOKEN ?? "dev",
    port: need("E2E_PORT"),
  };
}

/** A fresh Postgres database. dispose() drops it. */
async function createDatabase(env: Env, name: string) {
  const admin = new pg.Client({ connectionString: env.baseDatabaseURL });
  await admin.connect();
  try {
    await admin.query(`CREATE DATABASE "${name}"`);
  } finally {
    await admin.end();
  }
  const url = new URL(env.baseDatabaseURL);
  url.pathname = `/${name}`;
  return {
    url: url.toString(),
    async dispose() {
      const c = new pg.Client({ connectionString: env.baseDatabaseURL });
      await c.connect();
      try {
        await c.query(`DROP DATABASE IF EXISTS "${name}" WITH (FORCE)`);
      } finally {
        await c.end();
      }
    },
  };
}

/** A fresh Garage bucket that the dev key may use. dispose() empties and deletes it. */
async function createBucket(env: Env, name: string) {
  const admin = async (path: string, body?: unknown) => {
    const res = await fetch(`${env.garageAdmin}${path}`, {
      method: "POST",
      headers: { Authorization: `Bearer ${env.garageToken}`, "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (!res.ok) throw new Error(`garage admin ${path}: ${res.status} ${await res.text()}`);
    return (await res.json()) as { id: string };
  };
  const { id } = await admin("/v2/CreateBucket", { globalAlias: name });
  await admin("/v2/AllowBucketKey", {
    bucketId: id,
    accessKeyId: env.accessKeyId,
    permissions: { read: true, write: true, owner: true },
  });
  return {
    async dispose() {
      const s3 = new AwsClient({
        accessKeyId: env.accessKeyId,
        secretAccessKey: env.secretAccessKey,
        service: "s3",
        region: env.s3Region,
      });
      const base = `${env.s3Endpoint}/${name}`;
      for (let round = 0; round < 1000; round++) {
        const list = await s3.fetch(`${base}?list-type=2&max-keys=1000`);
        if (!list.ok) throw new Error(`list bucket: ${list.status}`);
        const keys = [...(await list.text()).matchAll(/<Key>([^<]*)<\/Key>/g)].map((m) => m[1]);
        if (keys.length === 0) break;
        for (const key of keys) {
          const encoded = (key ?? "").split("/").map(encodeURIComponent).join("/");
          const del = await s3.fetch(`${base}/${encoded}`, { method: "DELETE" });
          if (!del.ok) throw new Error(`delete ${key}: ${del.status}`);
        }
      }
      const res = await fetch(`${env.garageAdmin}/v2/DeleteBucket?id=${id}`, {
        method: "POST",
        headers: { Authorization: `Bearer ${env.garageToken}` },
      });
      if (!res.ok) throw new Error(`delete bucket: ${res.status} ${await res.text()}`);
    },
  };
}

/** Starts the e2e binary. Its log goes to .output/backend.log. */
function startServer(env: Env, databaseURL: string, bucket: string) {
  const bin = join(repoDir, "backend", "bin", "wabkp-e2e");
  const logFd = openSync(join(outputDir, "backend.log"), "w");
  const tmpDir = join(outputDir, "tmp");
  mkdirSync(tmpDir, { recursive: true });
  const child = spawn(bin, ["serve"], {
    stdio: ["ignore", logFd, logFd],
    env: {
      ...process.env,
      WABKP_E2E: "1",
      WABKP_HTTP_ADDR: `127.0.0.1:${env.port}`,
      WABKP_DATABASE_URL: databaseURL,
      WABKP_S3_BUCKET: bucket,
      WABKP_ADMIN_USERNAME: ADMIN_USER,
      WABKP_ADMIN_PASSWORD: ADMIN_PASSWORD,
      WABKP_COOKIE_SECURE: "false",
      WABKP_TMP_DIR: tmpDir,
      WABKP_LOG_FORMAT: "text",
      WABKP_SHUTDOWN_TIMEOUT: "5s",
    },
  });
  closeSync(logFd);
  const exited = new Promise<number | null>((done) => child.on("exit", (code) => done(code)));
  return { child, exited };
}

async function waitReady(baseURL: string, server: { child: ChildProcess }) {
  const deadline = Date.now() + 90_000;
  while (Date.now() < deadline) {
    if (server.child.exitCode !== null) {
      throw new Error(
        `the server exited with code ${server.child.exitCode}, see .output/backend.log`,
      );
    }
    try {
      const [ready, ctl] = await Promise.all([
        fetch(`${baseURL}/readyz`),
        fetch(`${baseURL}/__e2e/health`),
      ]);
      if (ready.ok && ctl.ok) return;
    } catch {
      // not listening yet
    }
    await new Promise((r) => setTimeout(r, 250));
  }
  throw new Error("timeout: the server did not become ready");
}

async function stopServer(server: { child: ChildProcess; exited: Promise<number | null> }) {
  if (server.child.exitCode !== null) return;
  server.child.kill("SIGTERM");
  const timer = setTimeout(() => server.child.kill("SIGKILL"), 20_000);
  await server.exited;
  clearTimeout(timer);
}

function runPlaywright(
  args: string[],
  extra: Record<string, string>,
  onStart: (stop: () => void) => void,
): Promise<number> {
  return new Promise((done) => {
    const child = spawn("pnpm", ["exec", "playwright", "test", ...args], {
      cwd: e2eDir,
      stdio: "inherit",
      env: { ...process.env, ...extra },
    });
    onStart(() => child.kill("SIGTERM"));
    child.on("exit", (code, signal) => done(code ?? (signal ? 1 : 0)));
  });
}

async function main(): Promise<number> {
  const mode = process.argv[2] ?? "test";
  if (mode !== "test" && mode !== "serve") throw new Error(`unknown mode "${mode}"`);
  const env = readEnv();
  const baseURL = `http://127.0.0.1:${env.port}`;
  const id = `${Date.now().toString(36)}${randomBytes(3).toString("hex")}`;

  rmSync(outputDir, { recursive: true, force: true });
  mkdirSync(outputDir, { recursive: true });

  const cleanups: (() => Promise<void>)[] = [];
  let code: number;
  const cleanup = async () => {
    for (const fn of cleanups.splice(0).reverse()) {
      try {
        await fn();
      } catch (err) {
        console.warn(`[e2e] cleanup failed: ${err instanceof Error ? err.message : String(err)}`);
      }
    }
  };
  // A Ctrl-C or a stop by mise still cleans up.
  let stopping: (() => void) | undefined;
  for (const sig of ["SIGINT", "SIGTERM"] as const) {
    process.on(sig, () => stopping?.());
  }

  try {
    const bucketName = `wabkp-e2e-${id}`;
    const db = await createDatabase(env, `wabkp_e2e_${id}`);
    cleanups.push(() => db.dispose());
    const bucket = await createBucket(env, bucketName);
    cleanups.push(() => bucket.dispose());
    log(`database wabkp_e2e_${id}, bucket ${bucketName}`);

    const server = startServer(env, db.url, bucketName);
    cleanups.push(() => stopServer(server));
    await waitReady(baseURL, server);
    log(`server ready at ${baseURL}`);

    if (mode === "serve") {
      await new Promise<void>((done) => {
        stopping = done;
        void server.exited.then(() => done());
      });
      code = 0;
    } else {
      code = await runPlaywright(
        process.argv.slice(3),
        {
          E2E_BASE_URL: baseURL,
          E2E_ADMIN_USER: ADMIN_USER,
          E2E_ADMIN_PASSWORD: ADMIN_PASSWORD,
          E2E_OUTPUT_DIR: outputDir,
        },
        (stop) => {
          stopping = stop;
        },
      );
    }
  } catch (err) {
    console.error(`[e2e] ${err instanceof Error ? err.message : String(err)}`);
    code = 1;
  } finally {
    await cleanup();
  }
  return code;
}

process.exitCode = await main();
