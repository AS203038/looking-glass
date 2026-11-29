# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM bufbuild/buf:latest AS buf-builder
ENV BUF_CACHE_DIR=/cache/buf
WORKDIR /opt/protobuf
COPY protobuf/buf.yaml protobuf/buf.lock protobuf/buf.gen.yaml ./
COPY protobuf/lookingglass ./lookingglass
RUN --mount=type=cache,id=buf,target=/cache/buf \
    buf generate

# CI reads the Node version from this line (.github/actions/setup-node).
FROM --platform=$BUILDPLATFORM node:26-alpine AS node-builder
ENV CI=true \
    PNPM_STORE_DIR=/pnpm/store
WORKDIR /opt
COPY package.json ./
RUN --mount=type=cache,id=npm,target=/root/.npm \
    npm install -g --no-audit --no-fund "$(node -p "require('./package.json').packageManager.split('+')[0]")"
COPY pnpm-workspace.yaml pnpm-lock.yaml ./
COPY webui/package.json ./webui/
COPY protobuf/package.json ./protobuf/
RUN --mount=type=cache,id=pnpm,target=/pnpm/store \
    pnpm install --frozen-lockfile
COPY webui ./webui
COPY --from=buf-builder /opt/protobuf/lookingglass ./protobuf/lookingglass
COPY --from=buf-builder /opt/protobuf/versionintercept ./protobuf/versionintercept
RUN pnpm --dir webui run build

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS go-builder
ENV CGO_ENABLED=0 \
    GOFLAGS=-buildvcs=false \
    GOMODCACHE=/go/pkg/mod \
    GOCACHE=/root/.cache/go-build
WORKDIR /opt
RUN apk add --no-cache --upgrade ca-certificates && \
    install -d -m 0755 \
        /rootfs/etc/looking-glass/communities \
        /rootfs/etc/looking-glass/routers \
        /rootfs/etc/looking-glass/rpki \
        /rootfs/run/secrets
COPY go.mod go.sum ./
RUN --mount=type=cache,id=gomod,target=/go/pkg/mod \
    go mod download
COPY --from=buf-builder /opt/protobuf/lookingglass ./protobuf/lookingglass
COPY pkg ./pkg
COPY cmd/server ./cmd/server
COPY --from=node-builder /opt/cmd/server/dist ./cmd/server/dist
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=untracked
RUN --mount=type=cache,id=gomod,target=/go/pkg/mod \
    --mount=type=cache,id=gobuild,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags="-s -w -X github.com/AS203038/looking-glass/pkg/utils.release=${VERSION}" \
      -o /opt/looking-glass ./cmd/server

FROM scratch AS final
ARG VERSION=untracked
LABEL org.opencontainers.image.title="Looking Glass" \
      org.opencontainers.image.description="Yet another looking glass project" \
      org.opencontainers.image.url="https://github.com/AS203038/looking-glass" \
      org.opencontainers.image.source="https://github.com/AS203038/looking-glass" \
      org.opencontainers.image.licenses="GPL-3.0-or-later" \
      org.opencontainers.image.version="$VERSION"
WORKDIR /
COPY --from=go-builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=go-builder --chown=65532:65532 /rootfs/ /
COPY --from=go-builder --chmod=0555 /opt/looking-glass /looking-glass
VOLUME ["/etc/looking-glass/communities", "/etc/looking-glass/routers", "/etc/looking-glass/rpki", "/run/secrets"]
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/looking-glass"]
