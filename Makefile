# Image URL to use all building/pushing image targets
IMG ?= controller:latest
# YEAR defines the year value used for substituting the YEAR placeholder in the boilerplate header.
YEAR ?= $(shell date +%Y)

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

# The API reference is written from the generated CRD, which has the doc comments, defaults and validation of the Go types.
API_DOCS = go run ./hack/crd-ref config/crd/bases/treebind.example.org_treebinds.yaml docs/api-reference.md

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects, the chart's copies of the CRD and the role, and the API reference.
	"$(CONTROLLER_GEN)" rbac:roleName=manager-role crd webhook paths="./..." output:crd:artifacts:config=config/crd/bases
	hack/sync-chart-crd.sh config/crd/bases/treebind.example.org_treebinds.yaml charts/treebind/templates/crd/treebinds.treebind.example.org.yaml
	hack/sync-chart-rbac.sh config/rbac/role.yaml charts/treebind/templates/rbac/manager-role.yaml
	$(API_DOCS)

.PHONY: api-docs
api-docs: ## Write docs/api-reference.md from the CRD as it is in config/crd/bases; make manifests does this after it generates the CRD.
	$(API_DOCS)

# The documentation site is built by Zensical from mkdocs.yml and the pages of docs/. Install it with
# pip install --require-hashes -r hack/docs/requirements.txt (docs/development.md says more).
ZENSICAL ?= zensical

.PHONY: docs-site
docs-site: ## Build the documentation site into site/, and fail on a broken link or a page that the menu lacks.
	hack/check-docs-nav.sh
	hack/docs-adr-index.sh
	"$(ZENSICAL)" build --strict --clean

.PHONY: docs-serve
docs-serve: ## Show the documentation site on http://localhost:8000 and rebuild it when a page changes.
	hack/docs-adr-index.sh
	"$(ZENSICAL)" serve

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.go.txt",year=$(YEAR) paths="./..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate fmt vet setup-envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

# The packages of the agent that work on a repository, with the repositories of the tests in the other format that Git has.
.PHONY: test-sha256
test-sha256: ## Run the tests of the agent that use a repository, with repositories that use SHA-256.
	GIT_DEFAULT_HASH=sha256 go test $(addprefix ./internal/agent/,app checkout commit loops maintain pull push scan subtree)

# The storage conformance suite (test/conformance) runs against the cluster of the current kubeconfig and builds nothing: the operator has
# to be installed. It has the build tag conformance, so `make test` does not build it. Its checks that fail are results in the report, and
# the exit status says only whether the suite ran to the end. A run that is still going after CONFORMANCE_MINUTES is ended by Ginkgo, with
# its cleanup and its report, and the timeout of go test, which kills the run with neither, is 15 minutes after that. The checks have
# 123 minutes between them when each takes all its time, so raise CONFORMANCE_MINUTES with TIMEOUT_SCALE.
ACCESS_MODE ?= ReadWriteOnce
REPORT_DIR ?= conformance-report
CONFORMANCE_MINUTES ?= 140

.PHONY: conformance
conformance: ## Run the storage conformance suite against STORAGE_CLASS (ACCESS_MODE=ReadWriteOnce|ReadWriteMany, REPORT_DIR, KEEP=1): exits 0 when it ran to the end, whatever the status, and non-zero when it did not.
	STORAGE_CLASS="$(STORAGE_CLASS)" ACCESS_MODE="$(ACCESS_MODE)" REPORT_DIR="$(abspath $(REPORT_DIR))" KEEP="$(KEEP)" TIMEOUT_SCALE="$(TIMEOUT_SCALE)" \
		go test -tags=conformance -count=1 -v ./test/conformance/ -timeout $$(( $(CONFORMANCE_MINUTES) + 15 ))m -ginkgo.timeout=$(CONFORMANCE_MINUTES)m -ginkgo.no-color

# The measurement of the footprint (test/footprint) has the build tag footprint, so `make test` does not build it. It runs the agent and the
# operator in containers of the local Docker, with an sshd of the machine and envtest, and needs no cluster. With the defaults it took
# 82 minutes, most of it the phases without changes, which FOOTPRINT_RUNS and FOOTPRINT_IDLE shorten (docs/development.md). The test
# fails at once when the settings need more than FOOTPRINT_TIMEOUT, as a timeout would leave its containers running.
FOOTPRINT_TIMEOUT ?= 240m

.PHONY: footprint
footprint: setup-envtest ## Measure the CPU and memory of the sync agent and of the operator, idle and while they sync (FOOTPRINT_RUNS, FOOTPRINT_IDLE, FOOTPRINT_FILES, FOOTPRINT_AGENT_MEMORY, FOOTPRINT_OPERATOR_MEMORY, FOOTPRINT_TIMEOUT). Needs Docker and an OpenSSH server binary, and no cluster.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" \
		go test -tags=footprint -count=1 -v ./test/footprint/ -timeout $(FOOTPRINT_TIMEOUT)

# TODO(user): To use a different vendor for e2e tests, modify the setup under 'tests/e2e'.
# The default setup assumes Kind is pre-installed and builds/loads the Manager Docker image locally.
# kubectl kuberc is disabled by default for test isolation; enable with:
# - KUBECTL_KUBERC=true
# CertManager is installed by default; skip with:
# - CERT_MANAGER_INSTALL_SKIP=true
KIND_CLUSTER ?= treebind-test-e2e
# A kind configuration for the cluster that setup-test-e2e creates, for a target that needs more than the one node of kind.
KIND_CONFIG ?=

.PHONY: setup-test-e2e
setup-test-e2e: ## Set up a Kind cluster for e2e tests if it does not exist
	@command -v $(KIND) >/dev/null 2>&1 || { \
		echo "Kind is not installed. Please install Kind manually."; \
		exit 1; \
	}
	@case "$$($(KIND) get clusters)" in \
		*"$(KIND_CLUSTER)"*) \
			echo "Kind cluster '$(KIND_CLUSTER)' already exists. Skipping creation." ;; \
		*) \
			echo "Creating Kind cluster '$(KIND_CLUSTER)'..."; \
			$(KIND) create cluster --name $(KIND_CLUSTER) $(if $(KIND_CONFIG),--config $(KIND_CONFIG)) ;; \
	esac

# The specs that cause a failure on purpose carry the Ginkgo label "failure", the specs that need several nodes the label "nodes", and
# the specs that wait for minutes the label "long" (test/e2e/setup_test.go). test-e2e leaves all three out, and test-e2e-failures,
# test-e2e-nodes and test-e2e-long run only theirs, the nodes on a cluster of three (hack/nodes/kind.yaml). Each target has its own
# timeout.
E2E_GO_TEST = KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) go test -tags=e2e ./test/e2e/ -v -ginkgo.v

.PHONY: test-e2e
test-e2e: setup-test-e2e manifests generate fmt vet ## Run the e2e tests, but not the ones that cause a failure, need several nodes or wait for minutes. Expected an isolated environment using Kind.
	$(E2E_GO_TEST) -ginkgo.label-filter='!failure && !nodes && !long' -timeout 30m
	$(MAKE) cleanup-test-e2e

.PHONY: test-e2e-failures
test-e2e-failures: setup-test-e2e manifests generate fmt vet ## Run only the e2e tests that cause a failure (label failure). Expected an isolated environment using Kind.
	$(E2E_GO_TEST) -ginkgo.label-filter=failure -timeout 60m
	$(MAKE) cleanup-test-e2e

.PHONY: test-e2e-nodes
test-e2e-nodes: KIND_CONFIG = hack/nodes/kind.yaml
test-e2e-nodes: setup-test-e2e manifests generate fmt vet ## Run only the e2e tests that need several nodes (label nodes), on a Kind cluster of three nodes that share a directory of the machine. Expected an isolated environment using Kind.
	$(E2E_GO_TEST) -ginkgo.label-filter=nodes -timeout 30m
	$(MAKE) cleanup-test-e2e

.PHONY: test-e2e-long
test-e2e-long: setup-test-e2e manifests generate fmt vet ## Run only the e2e tests that wait for minutes (label long). Expected an isolated environment using Kind.
	$(E2E_GO_TEST) -ginkgo.label-filter=long -timeout 45m
	$(MAKE) cleanup-test-e2e

.PHONY: test-chart
test-chart: setup-test-e2e ko ## Install the Helm chart on a Kind cluster, with images built from the checkout, and sync a Treebind through it. Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) KO=$(KO) KUBECTL=$(KUBECTL) hack/test-chart.sh
	$(MAKE) cleanup-test-e2e

.PHONY: test-conformance
test-conformance: setup-test-e2e ko ## Install the Helm chart on a Kind cluster, with images built from the checkout, and run the storage conformance suite against the class standard (local-path). Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) KO=$(KO) KUBECTL=$(KUBECTL) hack/test-conformance.sh
	$(MAKE) cleanup-test-e2e

.PHONY: test-conformance-nfs
test-conformance-nfs: KIND_CONFIG = hack/nfs/kind.yaml
test-conformance-nfs: setup-test-e2e ko ## Run the storage conformance suite in ReadWriteMany against an in-cluster NFS server, on a Kind cluster of three nodes. Needs a Linux host with the kernel modules nfsd and nfsv4. Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) KO=$(KO) KUBECTL=$(KUBECTL) hack/test-conformance-nfs.sh
	$(MAKE) cleanup-test-e2e

.PHONY: test-quickstart
test-quickstart: setup-test-e2e ko ## Run the commands of docs/quickstart.md and docs/examples/ on a Kind cluster, with the chart and the images of the checkout (RELEASED=1: of the release that the page installs). Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) KO=$(KO) KUBECTL=$(KUBECTL) RELEASED=$(RELEASED) hack/test-quickstart.sh
	$(MAKE) cleanup-test-e2e

.PHONY: test-drivers
test-drivers: ## Run the tests of the drivers of the bridge (integrations/), which need Node.js.
	node --test $(wildcard integrations/*/*.test.mjs)

.PHONY: test-recipes
test-recipes: setup-test-e2e ko ## Run the commands of the recipes of docs/recipes/ (RECIPES="name..." for some of them) on a Kind cluster, with the chart and the images of the checkout (RELEASED=1: of the release that the quickstart installs). Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) KO=$(KO) KUBECTL=$(KUBECTL) RELEASED=$(RELEASED) hack/test-recipes.sh $(RECIPES)
	$(MAKE) cleanup-test-e2e

.PHONY: test-upgrade
test-upgrade: setup-test-e2e ko ## Install the newest release on a Kind cluster (FROM_VERSION=x.y.z for another), upgrade it to the checkout and check that a Treebind keeps syncing and nothing is lost. Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) KO=$(KO) KUBECTL=$(KUBECTL) FROM_VERSION=$(FROM_VERSION) hack/test-upgrade.sh
	$(MAKE) cleanup-test-e2e

.PHONY: cleanup-test-e2e
cleanup-test-e2e: ## Tear down the Kind cluster used for e2e tests
	@$(KIND) delete cluster --name $(KIND_CLUSTER)

.PHONY: lint
lint: golangci-lint ## Run golangci-lint linter
	"$(GOLANGCI_LINT)" run

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	"$(GOLANGCI_LINT)" run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	"$(GOLANGCI_LINT)" config verify

.PHONY: secret-rules
secret-rules: ## Copy the rule file of the gitleaks release that hack/secretrules/go.mod names into third_party/gitleaks, and generate the rules of the agent's secret scan from it.
	hack/secretrules/rules.sh

.PHONY: secret-golden
secret-golden: ## Scan the corpus of the test of the secret scan with gitleaks itself, and write the findings that the test compares the agent's matcher with.
	hack/secretrules/golden.sh

.PHONY: vulncheck
vulncheck: govulncheck ## Fail when the code calls a known vulnerability, in a module or in the Go standard library
	"$(GOVULNCHECK)" ./...

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build the operator and agent binaries into bin/.
	go build -o bin/ ./cmd/...

.PHONY: run
run: manifests generate fmt vet ## Run the operator from your host.
	go run ./cmd/operator

# If you wish to build the manager image targeting other platforms you can use the --platform flag.
# (i.e. docker build --platform linux/arm64). However, you must enable docker buildKit for it.
# More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# Override BASE_IMAGE to build from another registry, e.g.
# make docker-build IMG=<img> BASE_IMAGE=docker.io/library/golang:1.26
.PHONY: docker-build
docker-build: ## Build the operator image.
	$(CONTAINER_TOOL) build $(if $(BASE_IMAGE),--build-arg BASE_IMAGE=$(BASE_IMAGE)) -t ${IMG} .

.PHONY: docker-push
docker-push: ## Push the operator image.
	$(CONTAINER_TOOL) push ${IMG}

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. More info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: ## Build and push the operator image for several platforms.
	# copy existing Dockerfile and insert --platform=${BUILDPLATFORM} into Dockerfile.cross, and preserve the original Dockerfile
	sed -e '1 s/\(^FROM\)/FROM --platform=\$$\{BUILDPLATFORM\}/; t' -e ' 1,// s//FROM --platform=\$$\{BUILDPLATFORM\}/' Dockerfile > Dockerfile.cross
	- $(CONTAINER_TOOL) buildx create --name treebind-builder
	$(CONTAINER_TOOL) buildx use treebind-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) $(if $(BASE_IMAGE),--build-arg BASE_IMAGE=$(BASE_IMAGE)) --tag ${IMG} -f Dockerfile.cross .
	- $(CONTAINER_TOOL) buildx rm treebind-builder
	rm Dockerfile.cross

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment. AGENT_IMG sets the agent image of the sync pods, which a release has to give.
	KUSTOMIZE="$(KUSTOMIZE)" hack/build-installer.sh "${IMG}" "${AGENT_IMG}" dist/install.yaml

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" apply -f -; else echo "No CRDs to install; skipping."; fi

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -; else echo "No CRDs to delete; skipping."; fi

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/default | "$(KUBECTL)" apply -f -

.PHONY: undeploy
undeploy: kustomize ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	"$(KUSTOMIZE)" build config/default | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -

##@ Development cluster

KIND_DEV_CLUSTER ?= treebind-dev

.PHONY: dev
dev: ko ## Create a kind cluster, build the images into it, deploy the operator and start the dev Git remote.
	@command -v $(KIND) >/dev/null 2>&1 || { \
		echo "Kind is not installed. Please install Kind manually."; \
		exit 1; \
	}
	@if $(KIND) get clusters | grep -qx "$(KIND_DEV_CLUSTER)"; then \
		echo "Kind cluster '$(KIND_DEV_CLUSTER)' already exists. Skipping creation."; \
	else \
		echo "Creating Kind cluster '$(KIND_DEV_CLUSTER)'..."; \
		$(KIND) create cluster --name $(KIND_DEV_CLUSTER); \
	fi
	@# Rerunning `make dev` must deploy into the dev cluster even when the
	@# current kubectl context has moved elsewhere in the meantime.
	@$(KIND) export kubeconfig --name $(KIND_DEV_CLUSTER)
	@# `deploy` rewrites the image in the tracked config/manager/kustomization.yaml.
	@# Put the file back on exit so a dev run never leaves a diff to commit.
	@set -e; \
	kustomization=config/manager/kustomization.yaml; \
	cp "$$kustomization" "$$kustomization.dev-bak"; \
	trap 'mv -f "$$kustomization.dev-bak" "$$kustomization"' EXIT; \
	export KO_DOCKER_REPO=kind.local KIND_CLUSTER_NAME=$(KIND_DEV_CLUSTER); \
	platform="linux/$$(go env GOARCH)"; \
	operator_img="$$("$(KO)" build --base-import-paths --platform="$$platform" ./cmd/operator)"; \
	agent_img="$$("$(KO)" build --base-import-paths --platform="$$platform" ./cmd/agent)"; \
	$(MAKE) install deploy IMG="$$operator_img"; \
	"$(KUBECTL)" -n treebind-system set env deployment/treebind-controller-manager AGENT_IMAGE="$$agent_img"; \
	"$(KUBECTL)" apply -k config/dev; \
	"$(KUBECTL)" -n treebind-system rollout status deployment/treebind-controller-manager --timeout=180s; \
	"$(KUBECTL)" -n treebind-dev rollout status deployment/git-remote --timeout=180s; \
	echo ""; \
	echo "The dev cluster is ready. Next steps:"; \
	echo ""; \
	echo "  kubectl apply -f config/samples/treebind_v1alpha1_treebind.yaml"; \
	echo "  kubectl get treebind,statefulset,service"; \
	echo "  kubectl -n treebind-system logs -l control-plane=controller-manager --prefix -f"; \
	echo "  kubectl -n treebind-system get lease   # HOLDER is the replica that reconciles"; \
	echo ""; \
	echo "  kubectl -n treebind-dev port-forward svc/git-remote 9418:9418 &"; \
	echo "  git clone git://127.0.0.1/sample.git"; \
	echo ""; \
	echo "Delete the cluster with 'make dev-down'."

.PHONY: dev-ssh
dev-ssh: ## Start an ssh Git remote in the dev cluster, with a deploy key and known hosts, and print a Treebind for it.
	@KUBECTL="$(KUBECTL)" hack/dev-ssh.sh

.PHONY: dev-down
dev-down: ## Delete the kind cluster used by 'make dev'.
	@$(KIND) delete cluster --name $(KIND_DEV_CLUSTER)

.PHONY: check-agent-image
check-agent-image: ko ## Build the agent image with ko and check that it runs Git and ssh as its user and as a random user ID (needs the network: it pulls alpine and installs OpenSSH).
	@image="$$(KO_DOCKER_REPO=ko.local "$(KO)" build --local --bare --platform="linux/$$(go env GOARCH)" ./cmd/agent)" && \
	hack/check-agent-image.sh "$$image"

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p "$(LOCALBIN)"

## Tool Binaries
KUBECTL ?= kubectl
KIND ?= kind
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
KO ?= $(LOCALBIN)/ko
GOVULNCHECK ?= $(LOCALBIN)/govulncheck

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.1
CONTROLLER_TOOLS_VERSION ?= v0.22.0
# The same ko version ci.yml and release.yml pin.
KO_VERSION ?= v0.19.1
GOVULNCHECK_VERSION ?= v1.10.0

#ENVTEST_VERSION is the controller-runtime version to use for setup-envtest, derived from go.mod
ENVTEST_VERSION ?= $(shell v='$(call gomodver,sigs.k8s.io/controller-runtime)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_VERSION manually (controller-runtime replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v")

#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell v='$(call gomodver,k8s.io/api)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_K8S_VERSION manually (k8s.io/api replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?[0-9]+\.([0-9]+).*/1.\1/')

GOLANGCI_LINT_VERSION ?= v2.13.1
.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: setup-envtest
setup-envtest: envtest ## Download the binaries required for ENVTEST in the local bin directory.
	@echo "Setting up envtest binaries for Kubernetes version $(ENVTEST_K8S_VERSION)..."
	@source hack/retry.sh; retry 3 "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path || { \
		echo "Error: Failed to set up envtest binaries for version $(ENVTEST_K8S_VERSION)."; \
		exit 1; \
	}

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: ko
ko: $(KO) ## Download ko locally if necessary.
$(KO): $(LOCALBIN)
	$(call go-install-tool,$(KO),github.com/google/ko,$(KO_VERSION))

.PHONY: govulncheck
govulncheck: $(GOVULNCHECK) ## Download govulncheck locally if necessary.
$(GOVULNCHECK): $(LOCALBIN)
	$(call go-install-tool,$(GOVULNCHECK),golang.org/x/vuln/cmd/govulncheck,$(GOVULNCHECK_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))
	@test -f .custom-gcl.yml && { \
		echo "Building custom golangci-lint with plugins..." && \
		source hack/retry.sh && retry 3 $(GOLANGCI_LINT) custom --destination $(LOCALBIN) --name golangci-lint-custom && \
		mv -f $(LOCALBIN)/golangci-lint-custom $(GOLANGCI_LINT); \
	} || true

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] && [ "$$(readlink -- "$(1)" 2>/dev/null)" = "$(1)-$(3)" ] || { \
set -e; \
source hack/retry.sh; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f "$(1)" ;\
retry 3 env GOBIN="$(LOCALBIN)" go install $${package} ;\
mv "$(LOCALBIN)/$$(basename "$(1)")" "$(1)-$(3)" ;\
} ;\
ln -sf "$$(realpath "$(1)-$(3)")" "$(1)"
endef

define gomodver
$(shell go list -m -f '{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}' $(1) 2>/dev/null)
endef
