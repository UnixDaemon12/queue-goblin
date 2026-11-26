# Queue Goblin container image: a static binary on distroless, as a non-root user,
# meant to run with a read-only root filesystem (see compose.yaml).
#
#   docker build -t queue-goblin:local --build-arg VERSION=$(git describe --always) \
#     --build-arg COMMIT=$(git rev-parse HEAD) .
#   docker buildx build --platform linux/amd64,linux/arm64 .
#
# COMMIT is the source commit (the build context has no .git for Go to
# stamp); `queue-goblin version` and the support bundle report it. Without
# it they say unknown.
#
# Reproducible (same commit, same bytes): set SOURCE_DATE_EPOCH to the commit
# time and write with rewrite-timestamp, to a file rather than the image store:
#   SOURCE_DATE_EPOCH=$(git log -1 --format=%ct) docker buildx build \
#     --platform linux/amd64 --build-arg VERSION=1.0.0 --build-arg COMMIT=$(git rev-parse HEAD) \
#     --build-arg SOURCE_DATE_EPOCH \
#     --output type=docker,dest=queue-goblin.tar,rewrite-timestamp=true .
#
# The Go stage runs on the building machine's own platform and cross-compiles
# for each target, so a multi-platform build needs no emulation: the final
# stage only copies files.
#
# Both base images are pinned by the digest of their multi-platform index; the
# tag beside each digest says what it was. To update, read the tag's index
# digest (docker buildx imagetools inspect TAG: the first Digest line), check
# that it lists linux/amd64 and linux/arm64, replace it here, rebuild,
# rescan, and note the change in the changelog.

FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOFLAGS=-trimpath \
    go build -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o /out/queue-goblin ./cmd/queue-goblin \
 && mkdir -m 0700 /out/data /out/keys

FROM gcr.io/distroless/static-debian13:nonroot@sha256:aafe993665bf6200db38a02c11a9351e782a84b6a45e7f33b6695638c88e3931
COPY --from=build /out/queue-goblin /queue-goblin
# The embedded TRaSH Guides snapshot and BIP-39 word list are MIT-licensed;
# their licences ship too.
ARG VERSION=dev
LABEL org.opencontainers.image.title="Queue Goblin" \
      org.opencontainers.image.description="Shows what is stuck in your *arr stack, where and why. Read-only by default." \
      org.opencontainers.image.source="https://github.com/UnixDaemon12/queue-goblin" \
      org.opencontainers.image.url="https://github.com/UnixDaemon12/queue-goblin" \
      org.opencontainers.image.documentation="https://github.com/UnixDaemon12/queue-goblin#readme" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.licenses="AGPL-3.0-or-later"
COPY LICENSE /licenses/LICENSE
COPY internal/trash/LICENSE-TRASH /licenses/LICENSE-TRASH
COPY internal/kit/LICENSE-BIP39 /licenses/LICENSE-BIP39
# /data holds Queue Goblin's data. /keys holds, apart from it, the master key that
# encrypts the settings saved in the web UI, so a backup of /data never holds
# the key. Queue Goblin makes the key on first start when the file does not exist;
# point QUEUE_GOBLIN_MASTER_KEY_FILE at a Docker secret to supply your own.
COPY --from=build --chown=65532:65532 --chmod=0700 /out/data /data
COPY --from=build --chown=65532:65532 --chmod=0700 /out/keys /keys
# QUEUE_GOBLIN_IMAGE_DEFAULTS=1 makes the binary use QUEUE_GOBLIN_LISTEN=:8484,
# QUEUE_GOBLIN_DATA_DIR=/data and QUEUE_GOBLIN_MASTER_KEY_FILE=/keys/master.key
# unless you set them. They are not set here as variables, so a compose file
# from before the rename that sets one under its old name still works
# (cmd/queue-goblin/image_defaults.go).
ENV QUEUE_GOBLIN_IMAGE_DEFAULTS=1
USER 65532:65532
EXPOSE 8484
VOLUME ["/data", "/keys"]
HEALTHCHECK --interval=30s --timeout=6s --start-period=20s --retries=3 CMD ["/queue-goblin", "healthcheck"]
ENTRYPOINT ["/queue-goblin"]
CMD ["serve"]
