# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# The meshi image: the binary with the web UI embedded, on distroless.
#
#   docker build --build-arg VERSION=v0.1.0 -t ghcr.io/ofzhur/meshi:v0.1.0 .
#   docker buildx build --platform linux/amd64,linux/arm64 ...   # multi-arch
#
# While go.mod replaces github.com/ofzhur/ump with ../ump (development),
# hand the ump checkout in as the build context "ump" (make docker-build-dev):
#
#   docker build --build-context ump=../ump .
#
# Without it the stage "ump" below is empty, which is what a go.mod
# without the replace needs.

# The base images are pinned by the digest of their multi-arch index; the
# tag is there for readers. A build uses the same images until a digest
# here changes, and Dependabot (.github/dependabot.yml) proposes new ones
# monthly. The references are written out, not built from ARGs, because
# Dependabot only updates literal ones: to build with another Go or
# Node.js, change the FROM line.

# The ump sources for a go.mod that replaces ump with ../ump; empty unless
# --build-context ump=DIR overrides this stage.
FROM scratch AS ump

# The web UI: built once, on the build machine's platform (its output is
# the same for every target).
FROM --platform=$BUILDPLATFORM node:22-alpine@sha256:2dcba0c1231f6aeb65339ab6c76a46f4c1e5f697de5a48243abdcbf50edbc498 AS ui
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY ui/ ./
RUN npm run build

# The binary, cross-compiled for the target platform.
FROM --platform=$BUILDPLATFORM golang:1.26@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src/meshi
COPY --from=ump / /src/ump/
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
	go mod download
COPY . .
COPY --from=ui /src/ui/dist ./ui/dist
RUN --mount=type=cache,target=/go/pkg/mod \
	--mount=type=cache,target=/root/.cache/go-build \
	CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
	go build -trimpath \
	-ldflags "-s -w -X github.com/ofzhur/meshi/internal/version.Version=${VERSION}" \
	-o /meshi ./cmd/meshi

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG VERSION=dev
LABEL org.opencontainers.image.title="meshi" \
	org.opencontainers.image.description="CAPSHI, the Cluster API infrastructure provider meshi: the inventory of your ISP accounts' servers, with an API and a web UI" \
	org.opencontainers.image.source="https://github.com/ofzhur/meshi" \
	org.opencontainers.image.licenses="Apache-2.0" \
	org.opencontainers.image.version="${VERSION}"
COPY --from=build /meshi /meshi
USER 65532:65532
EXPOSE 8080 8081 8082
ENTRYPOINT ["/meshi"]
