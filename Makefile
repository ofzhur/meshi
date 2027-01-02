# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# meshi: CAPSHI, the Cluster API infrastructure provider "meshi".

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMG ?= ghcr.io/ofzhur/meshi:$(VERSION)

CONTROLLER_GEN_VERSION ?= v0.23.0
ENVTEST_K8S_VERSION ?= 1.34.1
BIN := $(CURDIR)/bin
CONTROLLER_GEN := go run sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)
SETUP_ENVTEST := go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.22

# Helm and the chart's tools: the ones on PATH, else built into bin/ with
# go install on first use.
HELM_VERSION ?= v4.3.3
KUBECONFORM_VERSION ?= v0.8.0
HELM_DOCS_VERSION ?= v1.15.1
HELM ?= $(or $(shell command -v helm 2>/dev/null),$(BIN)/helm)
KUBECONFORM ?= $(or $(shell command -v kubeconform 2>/dev/null),$(BIN)/kubeconform)
HELM_DOCS ?= $(or $(shell command -v helm-docs 2>/dev/null),$(BIN)/helm-docs)
# The Kubernetes version the chart's manifests are validated against.
KUBERNETES_VERSION ?= 1.34.0
# The version of a release's chart and manifests: VERSION when it is a
# semantic version (a tag, v0.1.0), else the chart's own.
RELEASE_VERSION ?= $(shell echo '$(VERSION)' | grep -E '^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$$')
# While go.mod replaces ump with a local checkout, images build with that
# checkout as the build context "ump" (make docker-build-dev).
UMP_DIR ?= ../ump
# kind and the image make kind-test builds and installs; clusterctl and the
# image of make cluster-test.
KIND ?= kind
KIND_IMG ?= meshi:kind-test
CLUSTERCTL ?= clusterctl
CLUSTER_IMG ?= meshi:cluster-test
# make dist and make packages: the architectures, nfpm, which builds the
# packages, and FORCE=1 for a version that ends with -dirty.
DIST_ARCHS ?= amd64,arm64
NFPM_VERSION ?= v2.48.0
FORCE ?=
PACKAGING = go run ./packaging -version '$(VERSION)' -arch '$(DIST_ARCHS)' -nfpm-version '$(NFPM_VERSION)' $(if $(filter 1,$(FORCE)),-dirty)
# The images that make package-test installs the packages in, and those that
# it also runs the service in, with systemd.
PACKAGE_TEST_IMAGES ?= debian:12 debian:13 ubuntu:24.04 ubuntu:26.04 fedora:43 rockylinux/rockylinux:9 rockylinux/rockylinux:10
SERVICE_TEST_IMAGES ?= debian:13
# Those of the test with several machines and a PostgreSQL server: Debian or Ubuntu,
# whose own server it takes.
POSTGRES_TEST_IMAGES ?= debian:13
# The sign-in of make dev: token (the shared tokens and two demo
# accounts), all (sign-in sessions with local users and fake identity
# providers, as make dev-auth) or none. DEV_FLAGS are further flags of
# hack/devserver, for example DEV_FLAGS="--port 8081 --auth-idle-timeout 45s".
DEV_AUTH ?= token
DEV_FLAGS ?=
# Where meshi keeps everything with make dev and make ui-e2e: sqlite (a new
# database in a temporary directory) or kubernetes (envtest's
# kube-apiserver and etcd, which make then downloads once).
DEV_STORE ?= sqlite
DEV_STORE_NEEDS := $(if $(filter kubernetes,$(DEV_STORE)),envtest)
UMP_REPLACED := $(shell grep -Eq '^[[:space:]]*(replace[[:space:]]+)?github\.com/ofzhur/ump[[:space:]]+=>' go.mod && echo yes)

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
envtest: ## Download the envtest binaries (kube-apiserver, etcd) into bin/k8s; it tries for about four minutes, as GitHub refuses one now and then.
	@test -x $(BIN)/k8s/$(ENVTEST_K8S_VERSION)/kube-apiserver || for pause in 10 30 60 120 0; do \
		$(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(BIN)/k8s -p path >/dev/null && break; \
		test $$pause -gt 0 || exit 1; \
		echo "envtest: trying again in $$pause s" >&2; sleep $$pause; \
	done
	@test -x $(BIN)/k8s/$(ENVTEST_K8S_VERSION)/kube-apiserver || { d=$$(ls -d $(BIN)/k8s/k8s/$(ENVTEST_K8S_VERSION)-* 2>/dev/null | head -1); mkdir -p $(BIN)/k8s/$(ENVTEST_K8S_VERSION) && cp $$d/* $(BIN)/k8s/$(ENVTEST_K8S_VERSION)/; }

# PART=2/5 runs the second of five parts of the tests, as CI's jobs do
# (hack/test-part.sh); without it all of them run.
PART =

# How long the tests of one package may take, before go test ends them and
# says which one hangs. On CI's machines internal/controller, the longest,
# needs over an hour as a whole, and about ten minutes for one of twelve
# parts, or twice that while other packages run beside it.
TEST_TIMEOUT ?= $(if $(PART),30m,120m)

GO_TEST = go test -race -count=1 -timeout=$(TEST_TIMEOUT) $(if $(PART),-exec '$(CURDIR)/hack/test-part.sh $(PART)')

# The packages whose tests need a store: they use internal/testenv.
STORE_PACKAGES = $$(go list -f '{{.ImportPath}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... | grep ' github.com/ofzhur/meshi/internal/testenv' | cut -d ' ' -f 1)

.PHONY: test
test: test-envtest test-sqlite $(if $(MESHI_TEST_POSTGRES),test-postgres) ## Run the Go tests, those that need a store on each: envtest, SQLite, and PostgreSQL if MESHI_TEST_POSTGRES names a server (PART=2/5: the second of five parts).

.PHONY: test-envtest
test-envtest: envtest ## Run the Go tests, with envtest's kube-apiserver and etcd as the store.
	MESHI_TEST_STORE=envtest KUBEBUILDER_ASSETS=$(BIN)/k8s/$(ENVTEST_K8S_VERSION) $(GO_TEST) ./...

.PHONY: test-sqlite
test-sqlite: ## Run the Go tests that need a store, with SQLite as the store (no envtest).
	@test -n "$(STORE_PACKAGES)" || { echo "STORE_PACKAGES in the Makefile finds no package whose tests use internal/testenv" >&2; exit 1; }
	MESHI_TEST_STORE=sqlite $(GO_TEST) $(STORE_PACKAGES) ./internal/inprocess ./internal/sqlstore

# The tests on PostgreSQL need a server, and a superuser of it:
#   docker run --rm -d -p 127.0.0.1:5432:5432 -e POSTGRES_PASSWORD=meshi-test postgres:19
#   export MESHI_TEST_POSTGRES=postgres://postgres:meshi-test@127.0.0.1:5432/postgres
.PHONY: test-postgres
test-postgres: test-postgres-server ## Run the Go tests that need a store, with PostgreSQL as the store (MESHI_TEST_POSTGRES names the server).
	@test -n "$(STORE_PACKAGES)" || { echo "STORE_PACKAGES in the Makefile finds no package whose tests use internal/testenv" >&2; exit 1; }
	MESHI_TEST_STORE=postgres $(GO_TEST) $(STORE_PACKAGES) ./internal/sqlstore

# One test lets the server crash, so nothing else may use it meanwhile: -p 1 is
# one package after the other.
.PHONY: test-postgres-store
test-postgres-store: test-postgres-server ## Run the tests of the store alone, with PostgreSQL as the store, on a server that nobody else uses: one of them lets it crash.
	MESHI_TEST_STORE=postgres MESHI_TEST_POSTGRES_ALONE=true $(GO_TEST) -p 1 ./internal/sqlstore ./internal/sqlstore/contract

.PHONY: test-postgres-server
test-postgres-server:
	@test -n "$$MESHI_TEST_POSTGRES" || { echo "MESHI_TEST_POSTGRES has to name a PostgreSQL server for the tests, with a superuser: postgres://user:password@host:port/database" >&2; exit 1; }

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
ui-e2e: ui-build $(DEV_STORE_NEEDS) ## Run the UI's Playwright tests against the dev server (which embeds ui/dist).
	cd ui && DEV_STORE=$(DEV_STORE) KUBEBUILDER_ASSETS=$(BIN)/k8s/$(ENVTEST_K8S_VERSION) npm run e2e

##@ Build

.PHONY: build
build: ## Build bin/meshi (with whatever ui/dist holds).
	VERSION='$(VERSION)' hack/build.sh $(BIN)/meshi

.PHONY: dev
dev: $(DEV_STORE_NEEDS) ## Run meshi locally against fake Hetzner APIs (DEV_AUTH=token|all|none, DEV_STORE=sqlite|kubernetes).
	KUBEBUILDER_ASSETS=$(BIN)/k8s/$(ENVTEST_K8S_VERSION) go run ./hack/devserver --store=$(DEV_STORE) --auth=$(DEV_AUTH) $(DEV_FLAGS)

.PHONY: dev-auth
dev-auth: ## Run make dev with sign-in sessions: local users with TOTP, fake identity providers and role bindings.
	$(MAKE) dev DEV_AUTH=all

.PHONY: docker-build
docker-build: ## Build the container image (from a go.mod that does not replace ump).
	@if [ -n "$(UMP_REPLACED)" ]; then \
		echo "docker-build: go.mod replaces github.com/ofzhur/ump with a local directory; a release image builds against a published ump." >&2; \
		echo "  Drop the replace: go mod edit -dropreplace=github.com/ofzhur/ump && go get github.com/ofzhur/ump@<version>" >&2; \
		echo "  or build with the checkout in UMP_DIR ($(UMP_DIR)): make docker-build-dev" >&2; \
		exit 1; \
	fi
	docker build --build-arg VERSION=$(VERSION) -t $(IMG) .

.PHONY: docker-build-dev
docker-build-dev: ## Build the container image with the ump checkout in UMP_DIR (while go.mod replaces ump).
	@test -f $(UMP_DIR)/go.mod || { echo "docker-build-dev: no ump checkout in UMP_DIR=$(UMP_DIR)" >&2; exit 1; }
	docker build --build-context ump=$(UMP_DIR) --build-arg VERSION=$(VERSION) -t $(IMG) .

##@ Packages and Docker Compose

# The UI as it is now, with the packages that its lock file names.
ui/node_modules/.package-lock.json: ui/package-lock.json
	$(MAKE) ui-deps
.PHONY: ui-now
ui-now: ui/node_modules/.package-lock.json
	$(MAKE) ui-build

.PHONY: dist
dist: ui-now ## Build a release's archives, packages and Docker Compose files into dist/ (FORCE=1 for uncommitted changes).
	$(PACKAGING)

.PHONY: packages
packages: ui-now ## Build the deb and rpm packages into dist/ (FORCE=1 for uncommitted changes).
	$(PACKAGING) -packages

.PHONY: package-test
package-test: ui-now ## Install, upgrade, run and remove the packages in containers (PACKAGE_TEST_IMAGES, SERVICE_TEST_IMAGES, POSTGRES_TEST_IMAGES).
	PACKAGE_TEST_IMAGES='$(PACKAGE_TEST_IMAGES)' SERVICE_TEST_IMAGES='$(SERVICE_TEST_IMAGES)' POSTGRES_TEST_IMAGES='$(POSTGRES_TEST_IMAGES)' NFPM_VERSION='$(NFPM_VERSION)' packaging/test.sh

.PHONY: compose-test
compose-test: ## Build the image and run the Docker Compose files with it (deploy/compose/test.sh).
	BUILD=$(if $(UMP_REPLACED),docker-build-dev,docker-build) deploy/compose/test.sh

##@ Helm and releases

# go-install-tool: go install $(2) into bin/ unless the command $(1) runs.
define go-install-tool
@command -v $(1) >/dev/null 2>&1 || { echo "installing $(2) into $(BIN)"; GOBIN=$(BIN) go install $(2); }
endef

.PHONY: tool-helm tool-kubeconform tool-helm-docs
tool-helm:
	$(call go-install-tool,$(HELM),helm.sh/helm/v4/cmd/helm@$(HELM_VERSION))
tool-kubeconform:
	$(call go-install-tool,$(KUBECONFORM),github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION))
tool-helm-docs:
	$(call go-install-tool,$(HELM_DOCS),github.com/norwoodj/helm-docs/cmd/helm-docs@$(HELM_DOCS_VERSION))

.PHONY: chart-check
chart-check: tool-helm tool-kubeconform ## Lint the chart and validate what it renders (kubeconform); CRDs in sync.
	HELM=$(HELM) KUBECONFORM=$(KUBECONFORM) K8S_VERSION=$(KUBERNETES_VERSION) hack/chart-check.sh

.PHONY: chart-docs
chart-docs: tool-helm-docs ## Write the chart's README (values table) from values.yaml.
	$(HELM_DOCS) --chart-search-root charts --template-files README.md.gotmpl --sort-values-order file

.PHONY: chart-package
chart-package: tool-helm ## Package the chart into out/ (version: RELEASE_VERSION, else the chart's).
	mkdir -p out && printf '*\n' >out/.gitignore
	$(HELM) package charts/meshi -d out $(if $(RELEASE_VERSION),--version $(patsubst v%,%,$(RELEASE_VERSION)) --app-version $(patsubst v%,%,$(RELEASE_VERSION)))

.PHONY: release-manifests
release-manifests: tool-helm ## Render clusterctl's infrastructure-components.yaml and metadata.yaml into out/.
	HELM=$(HELM) VERSION=$(RELEASE_VERSION) hack/release-manifests.sh

# The kind test's image has no attestation manifests: kind load cannot
# import an image index whose attestation blobs docker save leaves out.
.PHONY: kind-test
kind-test: tool-helm ## Build the image, install the chart into a kind cluster and check it (hack/kind-test.sh).
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 $(MAKE) $(if $(UMP_REPLACED),docker-build-dev,docker-build) IMG=$(KIND_IMG)
	HELM=$(HELM) KIND=$(KIND) IMG=$(KIND_IMG) hack/kind-test.sh

.PHONY: cluster-test
cluster-test: tool-helm envtest ## Build the image, and make a first Talos cluster with the real Cluster API on servers that the test plays (hack/cluster-test.sh).
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 $(MAKE) $(if $(UMP_REPLACED),docker-build-dev,docker-build) IMG=$(CLUSTER_IMG)
	HELM=$(HELM) KIND=$(KIND) CLUSTERCTL=$(CLUSTERCTL) KUBERNETES_BIN=$(BIN)/k8s/$(ENVTEST_K8S_VERSION) IMG=$(CLUSTER_IMG) hack/cluster-test.sh

# It changes the network of the machine that it runs on, which has to be one to
# throw away: THROWAWAY=1 says so.
.PHONY: cluster-qemu
cluster-qemu: tool-helm ## Build the image and run clusters of real Talos on virtual machines (hack/cluster-qemu.sh); PARTS="cluster delete" runs some parts.
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 $(MAKE) $(if $(UMP_REPLACED),docker-build-dev,docker-build) IMG=$(KIND_IMG)
	mkdir -p out && printf '*\n' >out/.gitignore
	HELM=$(HELM) KIND=$(KIND) IMG=$(KIND_IMG) hack/cluster-qemu.sh $(PARTS)

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*?##/ { printf "  %-18s %s\n", $$1, $$2 } /^##@/ { printf "\n%s\n", substr($$0, 5) }' $(MAKEFILE_LIST)
