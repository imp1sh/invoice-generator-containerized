# syntax=docker/dockerfile:1

# Both base images are pinned by the digest of their multi-arch index
# (tag@digest): a tag that moves cannot change what gets built, and the
# build is reproducible. Dependabot (docker) bumps tag and digest together;
# by hand: skopeo inspect --format '{{.Digest}}' docker://alpine:3.22

# Build stage: compile the static Go binary for the target platform.
# The BUILDPLATFORM image runs on the build machine; GOOS/GOARCH select
# the target so buildx can build linux/amd64 and linux/arm64 from any
# host.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:7092ef53ed1c692a612acc4547cd4f7779deff8936f5e12bd0da12e61fc06b95 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/invoice ./cmd/invoice

# Runtime stage: Alpine + Chromium for the HTML renderer, Liberation
# fonts for the built-in fallback, ca-certificates for Paperless uploads
# and tzdata so the daily run dates its invoices in the right timezone.
FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
RUN apk add --no-cache \
        chromium \
        ttf-liberation \
        ca-certificates \
        tzdata \
        fontconfig

# Non-root user: the generated PDFs are written 0600, and headless
# Chrome keeps its sandbox (the generator only relaxes it for root).
RUN adduser -D -u 1000 invoice
COPY --from=build /out/invoice /usr/local/bin/invoice

# Chrome and fontconfig need writable HOME and cache directories — both
# live under /tmp, so the container also runs with a read-only root
# filesystem (mount an emptyDir at /tmp in Kubernetes).
ENV HOME=/tmp \
    XDG_CACHE_HOME=/tmp/.cache \
    TMPDIR=/tmp \
    INVOICE_DATA_DIR=/data \
    INVOICE_CHROME=/usr/bin/chromium-browser \
    INVOICE_FONT_REGULAR=/usr/share/fonts/liberation/LiberationSans-Regular.ttf \
    INVOICE_FONT_BOLD=/usr/share/fonts/liberation/LiberationSans-Bold.ttf

# The data volume with company.yaml, customers/, products/, invoices/
# and out/ is mounted here. The subdirectories exist in the image and
# are owned by the invoice user: a fresh named volume mounted over them
# inherits that ownership (the volume is initialized from the image
# content), so the generator can write its output without any chown
# step. An existing root-owned volume still needs a one-time chown.
RUN mkdir -p /data/customers /data/products /data/invoices /data/out \
        && chown -R invoice:invoice /data
USER invoice
VOLUME ["/tmp"]
WORKDIR /data
ENTRYPOINT ["/usr/local/bin/invoice"]
CMD ["help"]
