# syntax=docker/dockerfile:1

# CoreDNS, patched, for Corbie's authoritative platform zone. Build from core/build/coredns/:
#
#   docker build .
#
# Upstream's dnssec plugin answers NODATA below the apex with an NSEC whose type bitmap leaves out
# MX, so a validating resolver with aggressive negative caching (RFC 8198) denies the MX of a
# return-path name after any A or AAAA lookup of it. 0001-dnssec-zone-bitmap.patch adds MX, CAA,
# PTR, NAPTR, SVCB and HTTPS to that bitmap, with a test. Drop the patch and go back to the stock
# image once upstream fixes it.
#
# The image matches upstream's: the binary at /coredns with cap_net_bind_service, run as 65532.

FROM --platform=$BUILDPLATFORM golang:1.27.3-alpine AS build

RUN apk add --no-cache git libcap && \
    echo "nonroot:x:65532:65532:nonroot:/:/sbin/nologin" > /tmp/passwd && \
    echo "nonroot:x:65532:" > /tmp/group

# renovate: datasource=github-tags depName=coredns/coredns
ARG COREDNS_VERSION=v1.14.3
# The tag's commit, checked so a moved tag can't change what is built. A version bump updates both
# and confirms the patch still applies; the build fails otherwise.
ARG COREDNS_COMMIT=17fceec6d93fd1dde5ba6888c363f131ff6d647f

WORKDIR /src
RUN git clone --quiet --depth 1 --branch "${COREDNS_VERSION}" https://github.com/coredns/coredns.git . && \
    test "$(git rev-parse HEAD)" = "${COREDNS_COMMIT}"

COPY *.patch /patches/
RUN git apply --verbose /patches/*.patch

ENV GOTOOLCHAIN=local
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go test ./plugin/dnssec/

ARG TARGETOS=linux
ARG TARGETARCH

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH:-$(go env GOARCH)}" \
    go build -trimpath \
      -ldflags="-s -w -X github.com/coredns/coredns/coremain.GitCommit=${COREDNS_COMMIT}" \
      -o /out/coredns . && \
    setcap cap_net_bind_service=+ep /out/coredns

FROM scratch

COPY --from=build /tmp/passwd /etc/passwd
COPY --from=build /tmp/group /etc/group
COPY --from=build /out/coredns /coredns

USER 65532:65532
EXPOSE 53 53/udp
ENTRYPOINT ["/coredns"]
