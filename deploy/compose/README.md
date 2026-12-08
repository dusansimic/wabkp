# wabkp with Docker Compose

This directory runs wabkp with Postgres and Garage (S3). You need Docker with the Compose plugin.

## Start

```sh
cd deploy/compose
cp .env.example .env
# Fill in every empty value of .env. The commands are in the comments of the file.
docker compose up -d --build
```

To use the published image instead (no build), set `WABKP_IMAGE=ghcr.io/dusansimic/wabkp:latest` (or a version, for example `0.1.0`) in `.env`, then run:

```sh
docker compose pull app
docker compose up -d
```

The first build takes a few minutes (web app and Go binary). Then open `http://HOST:8080` (the port is `WABKP_PORT` in `.env`) and log in with `ADMIN_USERNAME` and `ADMIN_PASSWORD`. The owner is created at the first start, when the database has no users.

What happens at the first start:

- Postgres starts empty. The app creates the schemas and applies the migrations.
- Garage creates the access key and the bucket from `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY` and `S3_BUCKET` (`--single-node --default-bucket`). A restart keeps them and shows no error. You do nothing by hand.
- The app waits for the healthy state of Postgres and Garage. `docker compose ps` shows `healthy` for all three services when it is ready.

Useful commands:

```sh
docker compose ps
docker compose logs -f app
docker compose restart          # data and sessions stay
docker compose down             # stop and remove containers. The volumes stay.
docker compose down -v          # DANGER: also deletes all data and the device keys
printf '%s' 'new-password' | docker compose exec -T app /wabkp user set-password --username admin
```

Run two copies on one host (for tests): `docker compose -p other --env-file other.env up -d`, with another `WABKP_PORT` and `WABKP_IMAGE` in `other.env`.

## TLS reverse proxy (required)

The app speaks plain HTTP on port 8080. Put a reverse proxy with HTTPS in front of it, and do not expose port 8080 to the internet. With a proxy on the same host, bind the port to localhost: change the `ports` line of `compose.yaml` to `"127.0.0.1:8080:8080"`.

Caddy example:

```
wabkp.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Then set `TRUSTED_PROXIES` in `.env` to the address that the app sees for the proxy (for a proxy on the host, the Docker bridge gateway, for example `172.16.0.0/12`). The login rate limit and the session list use the client IP from `X-Forwarded-For` only for these addresses.

Keep `COOKIE_SECURE=true`. Set it to `false` only for a test without HTTPS.

## Back up

Two things hold your data:

1. **The Postgres volume `pgdata`.** It has the WhatsApp device keys, the message index and the staged messages. If you lose the keys, you must link the account again.
2. **S3 (Garage volumes `garage-meta` and `garage-data`).** It has the compressed messages and the media files.

Example for Postgres (a dump you can keep off the server):

```sh
docker compose exec -T postgres pg_dump -U wabkp -Fc wabkp > wabkp-$(date +%F).dump
```

Stop the app before you copy Garage volumes (`docker compose stop app garage`), or use the S3 tools of your storage service.

## Use another S3 service

1. Remove the `garage` service from `compose.yaml` (and its volumes, and the `garage` entry in `depends_on`).
2. In the `app` service, change `WABKP_S3_ENDPOINT`, `WABKP_S3_REGION`, `WABKP_S3_BUCKET`, `WABKP_S3_ACCESS_KEY_ID`, `WABKP_S3_SECRET_ACCESS_KEY` and `WABKP_S3_PATH_STYLE` to the values of your service.
3. Create the bucket yourself. The app does not create it.
4. Keep the bucket private.

## Update

With the published image, pull the new image:

```sh
docker compose pull app
docker compose up -d
```

To build from source:

```sh
git pull
docker compose up -d --build
```

See the root README for how to update whatsmeow. Compose stops the app with `SIGTERM` and waits up to 45 seconds. The app uses 30 seconds (`WABKP_SHUTDOWN_TIMEOUT`) to finish running tasks. A task that is not done is interrupted and runs again at the next start.

## Notes

- The image runs as the user 65532 (nonroot) and has no shell. The scratch directory `/tmp/wabkp` is an in-memory `tmpfs` (owner 65532). Exports are built on S3, not in this directory.
- `docker compose restart` restarts all services at the same time. The app can exit once because Postgres is not ready yet, and Docker starts it again (restart policy). This is normal.
- The Garage `rpc_secret` and admin token come from `.env`. The admin API (port 3903) and S3 (3900) are not published to the host.
