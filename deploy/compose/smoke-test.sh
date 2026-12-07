#!/usr/bin/env bash
# Smoke test of the Compose deployment (mise run test:compose).
#
# It builds the image, starts compose.yaml under a unique project name on a
# free host port, waits until all services are healthy, logs in through the
# real API with the admin credentials, checks /readyz and the web app, and
# removes everything again (containers, volumes, image).
#
# It does not touch other Compose projects or containers: all commands use the
# unique project name, and the secrets are in a temporary env file (the real
# .env of this directory is not read).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$here"

id="$(date +%s)-$RANDOM"
project="wabkp-smoke-$id"
image="wabkp-smoke:$id"
workdir="$(mktemp -d)"
envfile="$workdir/smoke.env"

rand_hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }

free_port() {
  if command -v node >/dev/null 2>&1; then
    node -e 'const s=require("net").createServer().listen(0,"127.0.0.1",()=>{console.log(s.address().port);s.close()})'
  else
    python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'
  fi
}

port="$(free_port)"
admin_user="smoke-admin"
admin_password="smoke-$(rand_hex 12)"

cat >"$envfile" <<EOF
POSTGRES_PASSWORD=$(rand_hex 24)
GARAGE_RPC_SECRET=$(rand_hex 32)
GARAGE_ADMIN_TOKEN=$(rand_hex 24)
S3_ACCESS_KEY_ID=GK$(rand_hex 12)
S3_SECRET_ACCESS_KEY=$(rand_hex 32)
S3_BUCKET=wabkp
ADMIN_USERNAME=$admin_user
ADMIN_PASSWORD=$admin_password
COOKIE_SECURE=false
TRUSTED_PROXIES=
WABKP_PORT=$port
WABKP_IMAGE=$image
WABKP_VERSION=smoke
WABKP_COMMIT=smoke
EOF

compose() { docker compose -p "$project" --env-file "$envfile" -f "$here/compose.yaml" "$@"; }

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    echo "--- smoke test failed (exit $status). Container state and logs:" >&2
    compose ps -a >&2 || true
    compose logs --tail 80 >&2 || true
  fi
  echo "--- cleaning up project $project"
  compose down -v --remove-orphans >&2 || true
  docker image rm -f "$image" >/dev/null 2>&1 || true
  rm -rf "$workdir"
  exit "$status"
}
trap cleanup EXIT

base="http://127.0.0.1:$port"
fail() { echo "FAIL: $*" >&2; exit 1; }

echo "--- building the image and starting project $project on port $port"
compose up -d --build --wait --wait-timeout 240

echo "--- /readyz"
ready="$(curl -fsS "$base/readyz")"
echo "$ready"
case "$ready" in *'"ok":true'*) ;; *) fail "/readyz is not ok" ;; esac

echo "--- /healthz"
curl -fsS "$base/healthz" >/dev/null

echo "--- web app"
index="$(curl -fsS "$base/")"
case "$index" in *'id="root"'*) ;; *) fail "index.html has no #root: the web app is not embedded" ;; esac
asset="$(printf '%s' "$index" | grep -o '/assets/[^"]*\.js' | head -n 1 || true)"
[ -n "$asset" ] || fail "index.html has no script asset"
curl -fsS -o /dev/null "$base$asset" || fail "asset $asset does not load"
# A client route returns the app too (history fallback).
spa="$(curl -fsS "$base/jobs")"
case "$spa" in *'id="root"'*) ;; *) fail "/jobs does not return the web app" ;; esac

echo "--- login with a wrong password is rejected"
code="$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
  -d "{\"username\":\"$admin_user\",\"password\":\"wrong-password\"}" \
  "$base/wabkp.v1.AuthService/Login")"
[ "$code" = "401" ] || fail "wrong password answered $code, expected 401"

echo "--- login with the admin credentials (Connect JSON)"
jar="$workdir/cookies.txt"
body="$(curl -fsS -c "$jar" -X POST -H 'Content-Type: application/json' \
  -d "{\"username\":\"$admin_user\",\"password\":\"$admin_password\"}" \
  "$base/wabkp.v1.AuthService/Login")"
echo "$body"
case "$body" in *"\"$admin_user\""*) ;; *) fail "login answer has no user name" ;; esac
# A cookie line in the jar has tab-separated fields. The header lines have none.
grep -q "$(printf '\t')" "$jar" || fail "no session cookie was set"

echo "--- GetMe with the session cookie"
me="$(curl -fsS -b "$jar" -X POST -H 'Content-Type: application/json' -d '{}' "$base/wabkp.v1.AuthService/GetMe")"
case "$me" in *"\"$admin_user\""*) ;; *) fail "GetMe answered: $me" ;; esac

echo "--- GetMe without a session is rejected"
code="$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{}' "$base/wabkp.v1.AuthService/GetMe")"
[ "$code" = "401" ] || fail "GetMe without a session answered $code, expected 401"

echo "--- the e2e control API is not in the image"
code="$(curl -sS -o /dev/null -w '%{content_type}' "$base/__e2e/health")"
case "$code" in *json*) fail "/__e2e/health answers like an API" ;; esac

echo "OK: compose smoke test passed"
