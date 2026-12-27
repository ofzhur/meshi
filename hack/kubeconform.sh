#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Runs kubeconform on manifests, strictly. It reads the schemas of the built-in
# kinds from raw.githubusercontent.com, which refuses one now and then for some
# minutes. That says nothing about the manifests: so it tries again, four times
# in about four minutes, and asks only for what is still missing. Anything else
# that is wrong fails at once.
#
#   hack/kubeconform.sh out/infrastructure-components.yaml
#
# KUBECONFORM and K8S_VERSION override the tool and the Kubernetes version. With
# KUBECONFORM_CACHE, a directory, several runs download no schema twice.

set -euo pipefail

cd "$(dirname "$0")/.."

bin=${KUBECONFORM:-$(command -v kubeconform || echo bin/kubeconform)}
cache=${KUBECONFORM_CACHE:-}
if [[ -z $cache ]]; then
	cache=$(mktemp -d)
	trap 'rm -rf "$cache"' EXIT
fi
mkdir -p "$cache"

for pause in 10 30 60 120 0; do
	status=0
	output=$("$bin" -strict -ignore-missing-schemas -summary -kubernetes-version "${K8S_VERSION:-1.34.0}" \
		-cache "$cache" "$@" 2>&1) || status=$?
	echo "$output"
	if ((status == 0 || pause == 0)) || [[ $output != *"failed downloading schema"* ]]; then
		exit "$status"
	fi
	echo "kubeconform: a schema could not be downloaded; trying again in $pause s" >&2
	sleep "$pause"
done
