# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# meshi: CAPSHI, the Cluster API infrastructure provider "meshi".

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMG ?= ghcr.io/ofzhur/meshi:$(VERSION)
LDFLAGS := -s -w -X github.com/ofzhur/meshi/internal/version.Version=$(VERSION)

CONTROLLER_GEN_VERSION ?= v0.23.0
ENVTEST_K8S_VERSION ?= 1.34.1
BIN := $(CURDIR)/bin
CONTROLLER_GEN := go run sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)
SETUP_ENVTEST := go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.22

.PHONY: all
all: build

##@ Development

.PHONY: generate
generate: ## Generate deepcopy code, the CRDs and the RBAC role, and copy the CRDs into the chart.
	$(CONTROLLER_GEN) object:headerFile=hack/boilerplate.go.txt paths=./api/...
	$(CONTROLLER_GEN) crd rbac:roleName=meshi-manager paths=./api/... paths=./internal/... output:crd:artifacts:config=config/crd/bases output:rbac:artifacts:config=config/rbac
	mkdir -p charts/meshi/files/crds && cp config/crd/bases/*.yaml charts/meshi/files/crds/

.PHONY: fmt
fmt: ## gofmt the Go code.
	gofmt -w $$(git ls-files '*.go' 2>/dev/null || find . -name '*.go' -not -path './ui/*')

.PHONY: vet
vet: ## go vet.
	go vet ./...

.PHONY: envtest
envtest: ## Download the envtest binaries (kube-apiserver, etcd) into bin/k8s.
	@test -x $(BIN)/k8s/$(ENVTEST_K8S_VERSION)/kube-apiserver || $(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(BIN)/k8s -p path >/dev/null
	@test -x $(BIN)/k8s/$(ENVTEST_K8S_VERSION)/kube-apiserver || { d=$$(ls -d $(BIN)/k8s/k8s/$(ENVTEST_K8S_VERSION)-* 2>/dev/null | head -1); mkdir -p $(BIN)/k8s/$(ENVTEST_K8S_VERSION) && cp $$d/* $(BIN)/k8s/$(ENVTEST_K8S_VERSION)/; }

.PHONY: test
test: envtest ## Run the Go tests, envtest ones included.
	KUBEBUILDER_ASSETS=$(BIN)/k8s/$(ENVTEST_K8S_VERSION) go test ./... -race -count=1

.PHONY: test-short
test-short: ## Run the Go unit tests only (no envtest).
	go test ./... -short -count=1

##@ UI

.PHONY: ui-deps
ui-deps: ## Install the UI's dependencies.
	cd ui && npm ci

.PHONY: ui-build
ui-build: ## Build the UI into ui/dist (embedded into the binary).
	cd ui && npm run build

.PHONY: ui-test
ui-test: ## Lint, type-check and unit-test the UI.
	cd ui && npm run lint && npm run typecheck && npm test

.PHONY: ui-e2e
ui-e2e: build envtest ## Run the UI's Playwright tests against the dev server.
	cd ui && KUBEBUILDER_ASSETS=$(BIN)/k8s/$(ENVTEST_K8S_VERSION) npm run e2e

##@ Build

.PHONY: build
build: ## Build bin/meshi (with whatever ui/dist holds).
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/meshi ./cmd/meshi

.PHONY: dev
dev: envtest ## Run meshi locally against an envtest API server and fake Hetzner APIs.
	KUBEBUILDER_ASSETS=$(BIN)/k8s/$(ENVTEST_K8S_VERSION) go run ./hack/devserver

.PHONY: docker-build
docker-build: ## Build the container image.
	docker build --build-arg VERSION=$(VERSION) -t $(IMG) .

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*?##/ { printf "  %-16s %s\n", $$1, $$2 } /^##@/ { printf "\n%s\n", substr($$0, 5) }' $(MAKEFILE_LIST)
