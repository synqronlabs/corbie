# syntax=docker/dockerfile:1

# The corbie image. Build from the repository root:
#
#   docker build -f build/Dockerfile .
#
# Generated code is never committed, so generate it first (make image does; otherwise run
# make luabox-wasm-check sqlc proto openapi): the binary embeds the routing-script sandbox guest
# and imports the bus messages, the Postgres queries, and the control-plane API server. The build
# refuses a context missing any generated tree rather than producing an image that fails at start.
#
# Kubernetes runs the image with a subcommand as its argument (ARCHITECTURE.md, "Services").
# The build context carries no .git, so VERSION is linked into the binary instead.

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build

RUN apk add --no-cache ca-certificates && \
    echo "nobody:x:65534:65534:nobody:/:/sbin/nologin" > /tmp/passwd && \
    echo "nobody:x:65534:" > /tmp/group

WORKDIR /src
ENV GOWORK=off

# Module files first, so dependency downloads are cached apart from source changes.
COPY go.* ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

RUN for generated in api/proto/gen store/postgres/gen routing/luabox/guest/dist controlplane/api/gen; do \
      [ -d "$generated" ] || { \
        echo "$generated is missing: run make luabox-wasm sqlc proto openapi before building the image" >&2; \
        exit 1; }; \
    done

ARG VERSION=unknown
ARG TARGETOS=linux
ARG TARGETARCH

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH:-$(go env GOARCH)}" \
    go build -trimpath \
      -ldflags="-s -w -X corbie.sh/cmd/corbie/cli.version=${VERSION}" \
      -o /out/service ./cmd/corbie

FROM scratch

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /tmp/passwd /etc/passwd
COPY --from=build /tmp/group /etc/group
COPY --from=build /out/service /bin/service

USER nobody
ENTRYPOINT ["/bin/service"]
