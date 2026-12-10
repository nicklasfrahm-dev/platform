################
### OpenTofu ###
################

OPENTOFU_ROOT_MODULE	?= deploy/opentofu
OPENTOFU_PLAN					?= $(OPENTOFU_ROOT_MODULE)/opentofu.tfplan
OPENTOFU_LOG					?= $(OPENTOFU_ROOT_MODULE)/tofu.log
OPENTOFU_ROOT_SOURCES	?= $(shell find $(OPENTOFU_ROOT_MODULE) -maxdepth 1 -type f -name '*.tf')

# OPENTOFU_ROOT_MODULE is overridable (e.g. `make opentofu-plan
# OPENTOFU_ROOT_MODULE=deploy/infra/prd-cloudrun-services`) so the same
# targets drive every root module under deploy/, not just deploy/opentofu.
$(OPENTOFU_PLAN): $(OPENTOFU_ROOT_SOURCES)
	tofu -chdir=$(OPENTOFU_ROOT_MODULE) init
	tofu -chdir=$(OPENTOFU_ROOT_MODULE) plan -out=opentofu.tfplan | tee $(OPENTOFU_LOG)
	@sed -i 's/\x1b\[[0-9;]*m//g' $(OPENTOFU_LOG)

opentofu-plan: $(OPENTOFU_PLAN) ## Plan the infrastructure changes.

.PHONY: opentofu-count
opentofu-count: opentofu-plan ## Count the number of changes in the plan.
	@tofu -chdir=$(OPENTOFU_ROOT_MODULE) show -json opentofu.tfplan | jq -r '(.resource_changes // [])[].change.actions | join(",")' | grep -Ecv '^no-op$$' || true

.PHONY: opentofu-apply
opentofu-apply: ## Apply the infrastructure changes.
	tofu -chdir=$(OPENTOFU_ROOT_MODULE) init
	tofu -chdir=$(OPENTOFU_ROOT_MODULE) apply -auto-approve

################
### Monorepo ###
################

MODULE     := github.com/nicklasfrahm-dev/platform
BIN_DIR    := bin

# Pinned (not @latest, unlike the other dev tools below): controller-gen's
# CRD/deepcopy output format can shift between versions, and we don't want
# that showing up as unrelated diff noise whenever someone re-runs `make
# manifests` on a different machine or at a different time.
CONTROLLER_GEN_VERSION := v0.17.2
# The kraut chart renders these CRDs through templates/crds.yaml (not Helm's
# crds/ directory), so `helm upgrade` and ArgoCD keep them up to date and the
# crds.install/crds.keep values apply.
CRD_OUTPUT_DIR         := charts/kraut/files/crds

GIT_TAG    := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")

LDFLAGS := -X $(MODULE)/pkg/version.tag=$(GIT_TAG)

SERVICES := $(notdir $(wildcard cmd/*))
WATCHABLE := $(patsubst cmd/%/.air.toml,%,$(wildcard cmd/*/.air.toml))

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help message
	@printf "\033[1mplatform — Go monorepo\033[0m\n\n"
	@printf "\033[36mUsage:\033[0m\n  make \033[36m<target>\033[0m\n\n"
	@awk '/^##@/ { \
		printf "\n\033[1m%s:\033[0m\n", substr($$0, 5) \
	} /^##> / { \
		n = index($$0, " ## "); \
		printf "  \033[36m%-24s\033[0m %s\n", substr($$0, 5, n - 5), substr($$0, n + 4) \
	} /^[a-zA-Z/_-]+:.*?## / { \
		split($$0, a, ":.*?## "); \
		printf "  \033[36m%-24s\033[0m %s\n", a[1], a[2] \
	}' $(MAKEFILE_LIST)

##@ Development

.PHONY: dev
dev: ## Start all services via Docker Compose (--profile dev)
	mkdir -p "$$(go env GOMODCACHE)" "$$(go env GOCACHE)"
	HOST_UID="$$(id -u)" HOST_GID="$$(id -g)" \
		HOST_GOMODCACHE="$$(go env GOMODCACHE)" HOST_GOCACHE="$$(go env GOCACHE)" \
		docker compose --profile dev up

.PHONY: generate
generate: ## Run go generate for all packages, and regenerate api/ deepcopy code
	go generate ./...
	controller-gen object paths=./api/...

.PHONY: manifests
manifests: ## Generate CRD YAML manifests from api/ Go types
	controller-gen crd paths=./api/... output:crd:artifacts:config=$(CRD_OUTPUT_DIR)

##> watch/<name> ## Run a service with hot reload (needs cmd/<name>/.air.toml)
.PHONY: $(addprefix watch/,$(WATCHABLE))
$(addprefix watch/,$(WATCHABLE)): watch/%:
	go tool air -c cmd/$*/.air.toml

##@ Build

##> build/<name> ## Build a service binary
.PHONY: $(addprefix build/,$(SERVICES))
$(addprefix build/,$(SERVICES)): build/%: generate
	@mkdir -p $(BIN_DIR)
	go build -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$* ./cmd/$*

.PHONY: build
build: $(addprefix build/,$(SERVICES)) ## Build all service binaries

# The default is where `up upgrade` installs releases, too.
INSTALL_DIR ?= $(HOME)/.local/bin

.PHONY: install
install: build/up ## Install the up CLI to ~/.local/bin
	@mkdir -p $(INSTALL_DIR)
	install -m 0755 $(BIN_DIR)/up $(INSTALL_DIR)/up

##> run/<name> ## Build and run a service, passing ARGS
.PHONY: $(addprefix run/,$(SERVICES))
$(addprefix run/,$(SERVICES)): run/%: build/%
	$(BIN_DIR)/$* $(ARGS)

##@ Quality

.PHONY: test
test: generate ## Run the full test suite
	go test ./...

.PHONY: lint
lint: ## Run golangci-lint
	golangci-lint run ./...

##@ Maintenance

.PHONY: tidy
tidy: ## Tidy and verify go module dependencies
	go mod tidy
	go mod verify

.PHONY: tools
tools: ## Install development tools (golangci-lint, controller-gen)
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
	go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)

.PHONY: clean
clean: ## Remove build artefacts
	rm -rf $(BIN_DIR)
