# syntax=docker/dockerfile:1.7

FROM alpine:3.22 AS frontend
COPY deploy/frontend-release.env /tmp/frontend-release.env
RUN set -eu; \
    . /tmp/frontend-release.env; \
    apk add --no-cache curl unzip; \
    curl --fail --location --show-error \
      --connect-timeout 10 --max-time 180 \
      --retry 5 --retry-delay 2 --retry-all-errors \
      "https://github.com/jxxghp/MoviePilot-Frontend/releases/download/${FRONTEND_VERSION}/dist.zip" \
      --output /tmp/dist.zip; \
    echo "${FRONTEND_SHA256}  /tmp/dist.zip" | sha256sum -c -; \
    unzip -q /tmp/dist.zip -d /frontend; \
    test "$(tr -d '\r\n' < /frontend/dist/version.txt)" = "${FRONTEND_VERSION}"; \
    rm -f /frontend/dist/nginx.conf /tmp/dist.zip /tmp/frontend-release.env

FROM node:22-alpine AS web-build
ARG NPM_REGISTRY=
ARG VERSION=v1.0.0
WORKDIR /web
RUN npm install -g pnpm@12
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN if [ -n "${NPM_REGISTRY}" ]; then pnpm config set registry "${NPM_REGISTRY}"; fi && \
    pnpm install --frozen-lockfile
COPY web/ ./
RUN MOVIEPILOT_WEB_VERSION="${VERSION}" pnpm build

FROM golang:1.26.3-alpine3.22 AS build
# 版本号由流水线注入（见 .github/workflows）；未传时沿用 internal/version.Version 默认值。
ARG VERSION=
ARG COMMIT=
ARG BUILD_DATE=
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod,sharing=locked \
    go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod,sharing=locked \
    --mount=type=cache,target=/root/.cache/go-build,sharing=locked \
    set -eu; \
    LDFLAGS="-s -w"; \
    if [ -n "${VERSION}" ]; then LDFLAGS="${LDFLAGS} -X github.com/moviepilot-go/moviepilot-go/internal/version.Version=${VERSION}"; fi; \
    if [ -n "${COMMIT}" ]; then LDFLAGS="${LDFLAGS} -X github.com/moviepilot-go/moviepilot-go/internal/version.Commit=${COMMIT}"; fi; \
    if [ -n "${BUILD_DATE}" ]; then LDFLAGS="${LDFLAGS} -X github.com/moviepilot-go/moviepilot-go/internal/version.BuildDate=${BUILD_DATE}"; fi; \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="${LDFLAGS}" -o /out/moviepilot-go ./cmd/moviepilot-go

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/moviepilot-go /app/moviepilot-go
COPY --from=web-build /web/dist-next /app/web/dist-next
COPY --from=frontend /frontend/dist /app/web/dist
EXPOSE 3000
USER nonroot:nonroot
ENTRYPOINT ["/app/moviepilot-go"]
