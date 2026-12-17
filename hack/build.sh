#!/bin/sh
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Builds the binary meshi. make build, the image (Dockerfile) and the files
# of a release (packaging/) all come from here.
#
#   VERSION=v0.1.0 GOOS=linux GOARCH=arm64 hack/build.sh /tmp/meshi
#
# The argument is the file to write, from the root of the repository.
# VERSION is what meshi version says; GOOS and GOARCH are go's. The binary
# needs no C library, and has neither the paths of this machine nor the
# state of its checkout in it: two builds of one commit are the same.

set -eu

output=${1:?the file to write}
cd "$(dirname "$0")/.."

CGO_ENABLED=0 exec go build -trimpath -buildvcs=false \
	-ldflags "-s -w -X github.com/ofzhur/meshi/internal/version.Version=${VERSION:?the version, such as v0.1.0}" \
	-o "$output" ./cmd/meshi
