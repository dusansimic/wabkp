# syntax=docker/dockerfile:1
#
# Image of wabkp: one static binary with the web app inside.
# Build:  docker build --build-arg VERSION=$(git describe --tags --always) \
#                      --build-arg COMMIT=$(git rev-parse --short HEAD) -t wabkp .
# Generated code (buf, sqlc) is committed, so the build needs no code generators.

# Stage 1: the web app. The pnpm version must match mise.toml.
FROM node:26-alpine AS web
ARG PNPM_VERSION=12.26.0
WORKDIR /src/frontend
RUN npm install --global pnpm@${PNPM_VERSION}
COPY frontend/package.json frontend/pnpm-lock.yaml frontend/pnpm-workspace.yaml ./
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile
COPY frontend/ ./
RUN pnpm build

# Stage 2: the Go binary. The web app is embedded from internal/web/dist.
FROM golang:1.27 AS api
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY backend/ ./
RUN rm -rf internal/web/dist && mkdir -p internal/web/dist
COPY --from=web /src/frontend/dist/ ./internal/web/dist/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w \
      -X github.com/dusansimic/wabkp/backend/internal/version.Version=${VERSION} \
      -X github.com/dusansimic/wabkp/backend/internal/version.Commit=${COMMIT}" \
    -o /out/wabkp ./cmd/wabkp
# The scratch directory of the app (WABKP_TMP_DIR), owned by the nonroot user.
RUN mkdir -p /out/tmp/wabkp

# Stage 3: the runtime image. No shell, no package manager, user 65532.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=api /out/wabkp /wabkp
COPY --from=api --chown=65532:65532 /out/tmp/wabkp /tmp/wabkp
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --start-period=20s --retries=5 \
    CMD ["/wabkp", "healthcheck"]
ENTRYPOINT ["/wabkp", "serve"]
