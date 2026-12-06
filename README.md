# wabkp

wabkp is a self-hosted WhatsApp backup app. It links to your WhatsApp account as a companion device (like WhatsApp Web). You choose chats and content types. The app archives messages (compressed) and media to S3 storage. You download each backup as a ZIP file (HTML viewer, JSON, WhatsApp-style TXT).

Status: early development. Phase P0 (scaffold) is done: the toolchain, the dev environment, and an empty app shell.

Stack: Go backend (single binary, SPA embedded), React 19 SPA, ConnectRPC with protobuf, Postgres, S3 (Garage in development).

## Repository layout

| Path        | Content                                               |
| ----------- | ----------------------------------------------------- |
| `proto/`    | Protobuf contracts and buf config                     |
| `backend/`  | Go module `github.com/dusansimic/wabkp/backend`       |
| `frontend/` | Vite + React + TypeScript app (shadcn/ui, Tailwind 4) |
| `deploy/`   | Deployment files (`deploy/dev/garage.toml` for dev)   |

Generated code (buf, sqlc) is committed: `backend/gen`, `frontend/src/gen`.

## Development

You need [mise](https://mise.jdx.dev) (2026.11 or newer) and Docker (or Podman). mise installs all other tools (Go, Node, pnpm, buf, sqlc, goose, golangci-lint). Experimental mise features are on in `mise.toml` because the dev services use mise daemons.

```sh
mise trust
mise install
mise run dev      # Postgres, Garage, backend, Vite. Ctrl-C stops all of them.
```

`mise run dev` prints the URL of the app. The Vite dev server proxies `/wabkp.v1.*` and `/files` to the backend.

Other tasks:

| Task                                     | What it does                                            |
| ---------------------------------------- | ------------------------------------------------------- |
| `mise run gen`                           | `buf generate` and `sqlc generate`                      |
| `mise run lint`                          | buf, golangci-lint, go vet, ESLint, Prettier, tsc       |
| `mise run test`                          | Go and frontend tests. Starts Postgres and Garage       |
| `mise run build`                         | Build the frontend, embed it, build `backend/bin/wabkp` |
| `mise run fmt`                           | Format all code                                         |
| `mise run //backend:migrate:new -- name` | New SQL migration                                       |

`mise run test` also works while `mise run dev` runs. The database tests create their own temporary database.

### Ports and git worktrees

mise daemons give every git worktree its own slot (1 to 511). The main checkout uses the base port. A linked worktree uses `base + slot`. Each worktree also has its own daemon state and its own database. So each worktree can pair its own WhatsApp device and run at the same time as the others.

| Service         | Base port | Variable (exported by mise) |
| --------------- | --------- | --------------------------- |
| Postgres        | 20000     | `POSTGRES_PORT`             |
| Garage S3       | 20600     | `GARAGE_PORT`               |
| Garage admin    | 21200     | `GARAGE_ADMIN_PORT`         |
| Backend API     | 21800     | `BACKEND_PORT`              |
| Vite dev server | 22400     | `WEB_PORT`                  |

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
