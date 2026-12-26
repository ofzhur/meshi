#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Runs kubeconform on manifests, strictly. It reads the schemas of the built-in
# kinds from raw.githubusercontent.com. When one cannot be downloaded it tries
# again, twice: that says nothing about the manifests. Anything else that is
# wrong fails at once.
#
#   hack/kubeconform.sh out/infrastructure-components.yaml
#
# KUBECONFORM and K8S_VERSION override the tool and the Kubernetes version. With
# KUBECONFORM_CACHE, a directory, no schema is downloaded twice.

set -euo pipefail

cd "$(dirname "$0")/.."

bin=${KUBECONFORM:-$(command -v kubeconform || echo bin/kubeconform)}
cache=()
if [[ -n ${KUBECONFORM_CACHE:-} ]]; then
	mkdir -p "$KUBECONFORM_CACHE"
	cache=(-cache "$KUBECONFORM_CACHE")
fi

for pause in 10 30 0; do
	status=0
	output=$("$bin" -strict -ignore-missing-schemas -summary -kubernetes-version "${K8S_VERSION:-1.34.0}" \
		${cache[@]+"${cache[@]}"} "$@" 2>&1) || status=$?
	echo "$output"
	if ((status == 0 || pause == 0)) || [[ $output != *"failed downloading schema"* ]]; then
		exit "$status"
	fi
	echo "kubeconform: a schema could not be downloaded; trying again in $pause s" >&2
	sleep "$pause"
done
