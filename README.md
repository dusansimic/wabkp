# wabkp

wabkp is a self-hosted WhatsApp backup app. It links to your WhatsApp account as a companion device (like WhatsApp Web). You choose chats and content types. The app archives messages (compressed) and media to S3 storage. You download each backup as a ZIP file (HTML viewer, JSON, WhatsApp-style TXT).

Stack: Go backend (single binary, web app embedded), React 19 SPA, ConnectRPC with protobuf, Postgres, S3 (Garage in the default deployment).

## Features

- Link one or more WhatsApp accounts with a QR code or a pairing code.
- Backup jobs per chat: a snapshot (one time) or continuous (new messages and media are saved while the app runs). Choose the content kinds (text, images, video, voice notes, audio, documents, stickers, profile pictures) and a date range.
- Older history: the app asks the phone for more history, with a slow and global rate limit.
- Messages are compressed (zstd, with a dictionary for each account) into one object per chat segment. Media files are stored once (de-duplicated by hash).
- Exports: a ZIP file with an HTML viewer (works offline, no JavaScript), JSON and TXT (the WhatsApp text format). Edits, deletions and reactions are merged. Times use the time zone of your browser.
- Single owner, session login (sessions are rows in the database, you can end them), rate limit for login.
- Account banners: the app warns you when WhatsApp rejects the client version, when an account is banned, or when the phone unlinked the device.
- Graceful stop: running tasks finish (up to a time limit), then the WhatsApp clients disconnect.

## Read this first: risks

- **This is an unofficial client.** It uses [whatsmeow](https://github.com/tulir/whatsmeow), a reverse-engineered implementation of the WhatsApp Web protocol. WhatsApp can ban an account that uses an unofficial client. wabkp only reads (it never sends messages), and it limits history requests, media retries and profile picture downloads. The risk is lower than for a bot, but **it is not zero. You use it at your own risk.** Do not use an account that you cannot lose.
- **The data is very sensitive.** The archive has your private chats and media. Media files are not encrypted by wabkp at rest (the segment header has a flag for it, but it is not implemented). Protect the database, the S3 bucket and the server. Never make the bucket public.
- **A TLS reverse proxy is required.** The app speaks plain HTTP. Put it behind a proxy with HTTPS (Caddy, nginx, Traefik) and keep `WABKP_COOKIE_SECURE=true`. Set `WABKP_TRUSTED_PROXIES` to the address of the proxy, so the login rate limit sees the real client IP.
- **Back up the Postgres volume.** Postgres holds the WhatsApp device keys. If you lose them, you must link the account again (the archived data in S3 and the index stay). Back up the S3 bucket too: the segments and media are only there.
- **Link the phone again after 14 days offline.** WhatsApp unlinks a companion device when the phone is offline for a long time. Keep the app running. The banner shows an unlinked account.
- Only one instance may run for a database. The app takes a Postgres advisory lock at start.

## Deploy with Docker Compose

The image is published at `ghcr.io/dusansimic/wabkp`. Tags: `latest` and `X.Y.Z` and `X.Y` (releases), `main` (the main branch), `sha-<commit>`.

```sh
cd deploy/compose
cp .env.example .env     # fill in every empty value (the file has the commands)
# In .env, set WABKP_IMAGE=ghcr.io/dusansimic/wabkp:latest (or a version)
docker compose pull app
docker compose up -d
```

To build from source, leave `WABKP_IMAGE` empty and run `docker compose up -d --build`.

This starts the app, Postgres and Garage (S3). The Garage key and bucket are created at the first start. See [deploy/compose/README.md](deploy/compose/README.md) for the TLS proxy, backups and external S3.

## Update

Update the app. With the published image, change the tag in `WABKP_IMAGE` (if you pin a version), then pull the image:

```sh
cd deploy/compose
docker compose pull app
docker compose up -d
```

To build from source:

```sh
git pull
cd deploy/compose
docker compose up -d --build
```

The app applies the database migrations at start.

### Update whatsmeow

WhatsApp changes its protocol and rejects old clients. whatsmeow follows these changes on its `main` branch. **Update whatsmeow every few weeks**, and at once when the app shows the "Update wabkp" banner:

```sh
cd backend
go get go.mau.fi/whatsmeow@main
go mod tidy
cd .. && mise run test
```

Then rebuild the image. The banner means that WhatsApp answered with `ClientOutdated`: the version of whatsmeow in your build is too old, and the account cannot connect until you update. Accounts of this app stay linked. Reconnect after the update. The app pins whatsmeow to a pseudo-version in `backend/go.mod`, so builds are repeatable.

## Configuration

All settings are environment variables. For each `WABKP_X` you can set `WABKP_X_FILE` instead. The app then reads the value from that file (Docker and Kubernetes secrets).

| Variable                         | Default      | Description                                                                                                    |
| -------------------------------- | ------------ | -------------------------------------------------------------------------------------------------------------- |
| `WABKP_HTTP_ADDR`                | `:8080`      | Address of the HTTP server.                                                                                    |
| `WABKP_DATABASE_URL`             | required     | Postgres URL, for example `postgres://user:pass@host:5432/wabkp?sslmode=disable`.                              |
| `WABKP_S3_ENDPOINT`              | required     | URL of the S3 API.                                                                                             |
| `WABKP_S3_REGION`                | `garage`     | S3 region.                                                                                                     |
| `WABKP_S3_BUCKET`                | `wabkp`      | S3 bucket. It must exist.                                                                                      |
| `WABKP_S3_ACCESS_KEY_ID`         | required     | S3 access key ID.                                                                                              |
| `WABKP_S3_SECRET_ACCESS_KEY`     | required     | S3 secret key.                                                                                                 |
| `WABKP_S3_PATH_STYLE`            | `true`       | Use path-style S3 URLs (needed for Garage and MinIO).                                                          |
| `WABKP_ADMIN_USERNAME`           | empty        | Owner name. The owner is created at start when there are no users. Set together with the password.             |
| `WABKP_ADMIN_PASSWORD`           | empty        | Owner password (first start only).                                                                             |
| `WABKP_COOKIE_SECURE`            | `true`       | Secure flag of the session cookie. Set `false` only without HTTPS (local tests).                               |
| `WABKP_TRUSTED_PROXIES`          | empty        | Comma separated IPs or CIDR ranges of reverse proxies. Their `X-Forwarded-For` is used for the client IP.      |
| `WABKP_SESSION_TTL`              | `720h`       | Absolute lifetime of a session.                                                                                |
| `WABKP_SESSION_IDLE_TTL`         | `168h`       | A session ends after this time without use.                                                                    |
| `WABKP_DEVICE_NAME`              | `wabkp`      | Device name that the phone shows in "Linked devices".                                                          |
| `WABKP_MEDIA_CONCURRENCY`        | `3`          | Number of parallel media downloads.                                                                            |
| `WABKP_HISTORY_REQUEST_INTERVAL` | `15s`        | Minimum time between two history requests to the phone (global).                                               |
| `WABKP_INBOX_RETENTION`          | `0`          | How long raw history blobs stay in S3 after import. `0` keeps them.                                            |
| `WABKP_EXPORT_TTL`               | `168h`       | Exports are deleted after this time. `0` keeps them.                                                           |
| `WABKP_TMP_DIR`                  | `/tmp/wabkp` | Scratch directory for media downloads. Must be writable.                                                       |
| `WABKP_SHUTDOWN_TIMEOUT`         | `30s`        | Time budget of a stop: requests and running tasks. Then tasks are interrupted and run again at the next start. |
| `WABKP_MEMORY_LIMIT_MIB`         | `200`        | Soft memory limit of the Go runtime (MiB). `0` turns it off. `GOMEMLIMIT` wins if set.                         |
| `WABKP_LOG_LEVEL`                | `info`       | `debug`, `info`, `warn` or `error`.                                                                            |
| `WABKP_LOG_FORMAT`               | `json`       | `json` or `text`.                                                                                              |

Commands of the binary: `wabkp serve`, `wabkp migrate`, `wabkp user set-password --username NAME` (password from the terminal or stdin), `wabkp healthcheck`, `wabkp version`.

## Repository layout

| Path         | Content                                                         |
| ------------ | --------------------------------------------------------------- |
| `proto/`     | Protobuf contracts and buf config                               |
| `backend/`   | Go module `github.com/dusansimic/wabkp/backend`                 |
| `frontend/`  | Vite + React + TypeScript app (shadcn/ui, Tailwind 4)           |
| `e2e/`       | Playwright tests and the runner script (own `package.json`)     |
| `deploy/`    | `deploy/compose` (deployment), `deploy/dev` (dev Garage config) |
| `Dockerfile` | Image build (web app, Go binary, distroless runtime)            |

Generated code (buf, sqlc) is committed: `backend/gen`, `frontend/src/gen`.

## Development

You need [mise](https://mise.jdx.dev) (2026.11 or newer) and Docker (or Podman). mise installs all other tools (Go, Node, pnpm, buf, sqlc, goose, golangci-lint). Experimental mise features are on in `mise.toml` because the dev services use mise daemons.

```sh
mise trust
mise install
mise run dev      # Postgres, Garage, backend, Vite. Ctrl-C stops all of them.
```

`mise run dev` prints the URL of the app. Log in with `admin` / `wabkp-dev-password` (dev values in `mise.toml`). The Vite dev server proxies `/wabkp.v1.*` and `/files` to the backend. Linking a real WhatsApp account needs a phone. Use a test account.

Other tasks:

| Task                                     | What it does                                             |
| ---------------------------------------- | -------------------------------------------------------- |
| `mise run gen`                           | `buf generate` and `sqlc generate`                       |
| `mise run lint`                          | buf, golangci-lint, go vet, ESLint, Prettier, tsc        |
| `mise run test`                          | Go and frontend tests. Starts Postgres and Garage        |
| `mise run build`                         | Build the frontend, embed it, build `backend/bin/wabkp`  |
| `mise run test:e2e`                      | Browser tests (Playwright) with a fake WhatsApp          |
| `mise run test:compose`                  | Build the image, start the Compose stack, log in, check  |
| `mise run fmt`                           | Format all code                                          |
| `mise run bench:archive`                 | Compression ratio and seal speed (uses at most 10 cores) |
| `docker build -t wabkp .`                | Build the image (see `Dockerfile` for the build args)    |
| `mise run //backend:migrate:new -- name` | New SQL migration                                        |

`mise run test` also works while `mise run dev` runs. The database tests create their own temporary database.

### End-to-end tests

`mise run test:e2e` builds the web app and a test binary `backend/bin/wabkp-e2e`, starts it with a new Postgres database and a new Garage bucket, runs the Playwright tests in `e2e/tests`, and removes the database and the bucket. Extra arguments go to Playwright: `mise run test:e2e -- --grep storage`. The first run installs Chromium (`mise run //e2e:browsers`). Failed tests leave traces, screenshots and videos in `e2e/.output/results`, the HTML report in `e2e/.output/report` and the server log in `e2e/.output/backend.log`. Run `cd e2e && pnpm exec playwright show-report .output/report` to open the report.

WhatsApp is never used. The test binary is built with the Go build tag `e2e` (`backend/internal/e2e`). It replaces the WhatsApp client with a script, and the tests control it over an HTTP API under `/__e2e/` (link a phone, send history and live messages, make media downloads fail, unlink). The production binary does not contain this code. A test binary refuses to start without `WABKP_E2E=1`, and a production binary refuses to start when `WABKP_E2E` is set. The control API has no authentication: never run the test binary where others can reach it.

The test server listens on `E2E_PORT` (base port 23000, one slot for each git worktree). `mise daemons start e2e` runs it by hand (after `mise run build:e2e`), for example to try the control API with curl: `curl http://127.0.0.1:$E2E_PORT/__e2e/fixture`.

`mise run test:compose` builds the image, starts `deploy/compose/compose.yaml` under a unique project name on a free port with temporary secrets, logs in through the API, checks `/readyz` and the web app, and removes the containers, volumes and image. It does not touch other Compose projects.

### CI

GitHub Actions workflows are in `.github/workflows`. They install all tools with mise (`jdx/mise-action`, versions from `mise.toml` and `mise.lock`) and start Postgres and Garage with the same mise container daemons as local work. `WABKP_TEST_REQUIRE_SERVICES=1` makes missing services fail the tests.

| Workflow      | Runs on                                                                                      | Jobs and local command                                                                                                                                                                                                                                                                                        |
| ------------- | -------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ci.yml`      | pull requests, push to `main`, manual                                                        | lint + generated code check (`mise run lint`, `mise run gen` then `git diff --exit-code`), backend tests with coverage (`mise daemons start postgres garage && mise run //backend:test:coverage`), frontend tests with coverage (`mise run //frontend:test:coverage`), end-to-end tests (`mise run test:e2e`) |
| `compose.yml` | push to `main`, manual, pull requests that change `Dockerfile`, `.dockerignore` or `deploy/` | image build and Compose smoke test (`mise run test:compose`)                                                                                                                                                                                                                                                  |
| `race.yml`    | push to `main`, every Monday, manual                                                         | Go tests with the race detector and random order (`mise run //backend:test:race`)                                                                                                                                                                                                                             |
| `release.yml` | push of `v*` tags, push to `main`, manual                                                    | build and push the image to `ghcr.io/dusansimic/wabkp`                                                                                                                                                                                                                                                        |

New runs of the same pull request cancel the older runs. The end-to-end job uploads `e2e/.output/` as an artifact (7 days) when it fails. Coverage numbers are in the job summary.

### Ports and git worktrees

mise daemons give every git worktree its own slot (1 to 511). The main checkout uses the base port. A linked worktree uses `base + slot`. Each worktree also has its own daemon state and its own database. So each worktree can pair its own WhatsApp device and run at the same time as the others.

| Service         | Base port | Variable (exported by mise) |
| --------------- | --------- | --------------------------- |
| Postgres        | 20000     | `POSTGRES_PORT`             |
| Garage S3       | 20600     | `GARAGE_PORT`               |
| Garage admin    | 21200     | `GARAGE_ADMIN_PORT`         |
| Backend API     | 21800     | `BACKEND_PORT`              |
| Vite dev server | 22400     | `WEB_PORT`                  |
| E2E test server | 23000     | `E2E_PORT`                  |

The bases are more than 512 apart, so slots do not overlap. All services are container or process daemons declared in `mise.toml` with `port = { auto = true, base = N }`. mise exports the resolved ports to tasks, to `[env]` templates (for example `WABKP_DATABASE_URL`) and to the daemons. To pin one checkout to other ports, redeclare the daemon in a git-ignored `mise.local.toml`.

Useful commands:

```sh
mise daemons ls                  # daemons of this checkout
mise daemons start               # only Postgres and Garage (group "default")
mise daemons start --group dev   # everything
mise daemons logs backend --follow
mise daemons stop --all
```

### Dev credentials

The Garage dev key, secret and bucket are fixed values in `mise.toml`. Garage creates the key and the bucket at first start (`--single-node --default-bucket`). A restart keeps them. They are only for local development.

### Never run two backends on one database

WhatsApp device keys live in Postgres. The backend takes a Postgres advisory lock at start. A second instance exits with an error.

## License

BSD-2-Clause. See `LICENSE`.
