SHELL := /bin/bash
.DEFAULT_GOAL := help

# Built outside any parent go.work: local runs match CI.
export GOWORK := off

GO ?= go
GOLANGCI_LINT ?= golangci-lint
MODULE := $(shell GOWORK=off $(GO) list -m)
COVER_DIR := cover
BIN_DIR := bin
GOEXE := $(shell $(GO) env GOEXE)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo devel)
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X $(MODULE)/internal/platform/buildinfo.version=$(VERSION) -X $(MODULE)/internal/platform/buildinfo.commit=$(COMMIT) -X $(MODULE)/internal/platform/buildinfo.buildDate=$(BUILD_DATE)
PLATFORMS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
# test/acceptance runs in its own job; test/platform runs only in
# platform-scenarios.yml, against a deployment, and is evidence rather than coverage.
UNIT_PKGS = $(shell GOWORK=off $(GO) list ./... | grep -v -e /test/acceptance -e /test/platform)
ACC_PKGS ?= $(UNIT_PKGS)
FUZZ_PKGS ?= ./internal/kernel/antpath ./internal/artifacts/ecosystem/huggingface/xet ./internal/artifacts/ecosystem/nuget ./internal/kernel ./internal/artifacts/core/layout ./internal/artifacts/core/aql ./internal/platform/archive ./internal/artifacts/core/item ./internal/federation/core/peer ./internal/federation/core/pairing ./internal/workers/adapters/sandbox
UNIT_RUN ?= ^TestUnit
ACC_RUN ?= ^TestAcc
ACCEPT_RUN ?= ^TestAcc
COVERPKG ?= $(MODULE)/...
CONAN_COVERPKG ?= $(MODULE)/internal/artifacts/ecosystem/conan/...
ACCEPT_TIMEOUT ?= 15m

## help: list targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/^## //' | column -t -s ':'

## init: rename the module after creating a repository from the template (make init NAME=<repo>)
init:
	@test -n "$(NAME)" || { echo "usage: make init NAME=<repository name>"; exit 1; }
	@grep -rl --exclude-dir=.git artifactweave . | xargs sed -i.bak 's/artifactweave/$(NAME)/g'
	@find . -name '*.bak' -not -path './.git/*' -delete
	$(GO) mod tidy
	@echo "renamed to github.com/weaveplatform/$(NAME); review README.md and CODEOWNERS"

## fmt: apply the formatters configured in .golangci.yml
fmt:
	$(GOLANGCI_LINT) fmt --config .golangci.yml ./...

## fmt-check: fail when the formatters in .golangci.yml would change anything
# golangci-lint run does not report golines, so line wrapping drifted unseen
# until this check; fmt --diff prints each change and exits 1 when there is one.
fmt-check:
	$(GOLANGCI_LINT) fmt --config .golangci.yml --diff ./...

## lint: the formatting check, then golangci-lint over the whole module
lint: fmt-check
	$(GOLANGCI_LINT) run --config .golangci.yml --new=false --fix=false ./...

## vet: go vet
vet:
	$(GO) vet ./...

## test-names: check every Go test entry point has an explicit unit or acceptance kind
test-names:
	$(GO) run ./tools/testnames

## test: TestUnit tests (race, shuffle) and owned fuzz seed corpora; coverage to cover/unit
# Each test binary writes its coverage to a directory of its own under
# cover/unit/parts (tools/coverexec), merged into cover/unit afterwards: in
# one shared directory, binaries finishing together rename onto the same
# covmeta file, which Windows refuses (issue 368). The merge keeps cover/unit
# the flat directory that make cover and the coverage job read.
# The growing server route matrices exceed Go's default 10-minute package
# deadline on Windows with race and coverage enabled; keep a bounded 15 minutes.
# The package lists reach the recipe through the environment, never its text:
# on Windows the command make runs is cut at 8,191 characters, and the unit
# list that CI passes was already about 4,000 when that broke the lane
# (issue 1168).
test: export UNIT_PKGS_LIST = $(strip $(UNIT_PKGS))
test: export FUZZ_PKGS_LIST = $(strip $(FUZZ_PKGS))
test: test-names
	@rm -rf $(COVER_DIR)/unit && mkdir -p $(COVER_DIR)/unit/parts $(BIN_DIR)
	$(GO) build -o $(BIN_DIR)/coverexec$(GOEXE) ./tools/coverexec
	@test -n "$$UNIT_PKGS_LIST$$FUZZ_PKGS_LIST" || { echo "Go unit lane selected zero tests and fuzz seeds" >&2; exit 1; }
	@if [ -n "$$UNIT_PKGS_LIST" ]; then \
		$(GO) test -timeout=15m -race -shuffle=on -count=1 -cover -coverpkg=$(COVERPKG) -run '$(UNIT_RUN)' -exec=$(CURDIR)/$(BIN_DIR)/coverexec$(GOEXE) $$UNIT_PKGS_LIST -args -test.gocoverdir=$(CURDIR)/$(COVER_DIR)/unit/parts; \
	fi
	@if [ -n "$$FUZZ_PKGS_LIST" ]; then \
		$(GO) test -timeout=15m -race -shuffle=on -count=1 -cover -coverpkg=$(COVERPKG) -run '^Fuzz' -exec=$(CURDIR)/$(BIN_DIR)/coverexec$(GOEXE) $$FUZZ_PKGS_LIST -args -test.gocoverdir=$(CURDIR)/$(COVER_DIR)/unit/parts; \
	fi
	@parts=($(COVER_DIR)/unit/parts/*/); IFS=,; $(GO) tool covdata merge -i="$${parts[*]}" -o=$(COVER_DIR)/unit
	@rm -rf $(COVER_DIR)/unit/parts

## accept-go: selected TestAcc package suites on Linux; coverage to cover/accept-go
accept-go: test-names
	@rm -rf $(COVER_DIR)/accept-go && mkdir -p $(COVER_DIR)/accept-go/parts $(BIN_DIR)
	$(GO) build -o $(BIN_DIR)/coverexec$(GOEXE) ./tools/coverexec
	@test -n "$(strip $(ACC_PKGS))" || { echo "Go acceptance lane selected zero packages" >&2; exit 1; }
	$(GO) test -timeout=15m -count=1 -cover -covermode=atomic -coverpkg=$(COVERPKG) -run '$(ACC_RUN)' -exec=$(CURDIR)/$(BIN_DIR)/coverexec$(GOEXE) $(ACC_PKGS) -args -test.gocoverdir=$(CURDIR)/$(COVER_DIR)/accept-go/parts
	@parts=($(COVER_DIR)/accept-go/parts/*/); IFS=,; $(GO) tool covdata merge -i="$${parts[*]}" -o=$(COVER_DIR)/accept-go
	@rm -rf $(COVER_DIR)/accept-go/parts

## accept: godog acceptance features against the coverage-instrumented binary (Linux; needs Docker for @storage)
accept: test-names
	@rm -rf $(COVER_DIR)/accept && mkdir -p $(COVER_DIR)/accept
	ARTIFACTWEAVE_GOCOVERDIR=$(CURDIR)/$(COVER_DIR)/accept $(GO) test -timeout=$(ACCEPT_TIMEOUT) -count=1 -run '$(ACCEPT_RUN)' ./test/acceptance/...

## conan-accept: pinned Conan 1/2 native client tests, with covdata for the shared coverage gate
conan-accept:
	@rm -rf $(COVER_DIR)/conan && mkdir -p $(COVER_DIR)/conan/parts $(BIN_DIR)
	$(GO) build -o $(BIN_DIR)/coverexec$(GOEXE) ./tools/coverexec
	$(GO) test -timeout=15m -count=1 -cover -covermode=atomic -coverpkg=$(CONAN_COVERPKG) -run '^TestAccConan' -exec=$(CURDIR)/$(BIN_DIR)/coverexec$(GOEXE) ./test/server/artifacts/conan -args -test.gocoverdir=$(CURDIR)/$(COVER_DIR)/conan/parts
	@parts=($(COVER_DIR)/conan/parts/*/); IFS=,; $(GO) tool covdata merge -i="$${parts[*]}" -o=$(COVER_DIR)/conan
	@rm -rf $(COVER_DIR)/conan/parts

## e2e: bounded read-only public registry probes (Linux/amd64; pinned native clients required)
# Explicitly isolated from gate/accept and its merged coverage. Outcomes are
# retained even when an upstream is unavailable; assertions are never retried.
e2e:
	@test "$$(uname -s)/$$(uname -m)" = "Linux/x86_64" || { echo "e2e requires Linux/amd64" >&2; exit 1; }
	ARTIFACTWEAVE_E2E=1 ARTIFACTWEAVE_E2E_REPORT_DIR="$${ARTIFACTWEAVE_E2E_REPORT_DIR:-$(CURDIR)/upstream-report}" $(GO) test -tags=e2e -timeout=35m -count=1 -run '^TestAccRealUpstreams$$' -v ./test/acceptance

# The Terraform scenarios applied against artifactweave: the app-layer
# references in deploy/artifactweave/terraform.
TERRAFORM_SCENARIOS ?= deploy/artifactweave/terraform/repositories \
	deploy/artifactweave/terraform/identity deploy/artifactweave/terraform/oidc \
	deploy/artifactweave/terraform/cdn-repositories \
	deploy/artifactweave/terraform/remote-repositories \
	deploy/artifactweave/terraform/virtual-repositories \
	deploy/artifactweave/terraform/webhooks \
	deploy/artifactweave/terraform/single-replication \
	deploy/artifactweave/terraform/projects \
	deploy/artifactweave/terraform/package-cleanup \
	deploy/artifactweave/terraform/archive-policy \
	deploy/artifactweave/terraform/configuration \
	deploy/artifactweave/terraform/reverse-proxy \
	deploy/artifactweave/terraform/general-security \
	deploy/artifactweave/terraform/ldap-groups \
	deploy/artifactweave/terraform/trashcan \
	deploy/artifactweave/terraform/federated-repositories \
	deploy/artifactweave/terraform/distribution-keys \
	deploy/artifactweave/terraform/workers

## terraform: validate the Terraform scenarios against the pinned providers from a filesystem mirror (TERRAFORM_MODE=apply also applies, plans and destroys each against one -cover server or a local TERRAFORM_IMAGE on Linux; TERRAFORM_SCHEMA=write regenerates the committed provider name list instead of checking it)
# Apply writes the server's coverage to cover/terraform for make cover; CI
# uploads it as cover-terraform.
terraform:
ifeq ($(TERRAFORM_MODE),apply)
ifneq ($(TERRAFORM_IMAGE),)
	env -u GOCOVERDIR TERRAFORM_IMAGE="$$TERRAFORM_IMAGE" TERRAFORM_SCHEMA=$(TERRAFORM_SCHEMA) ./test/terraform/run.sh apply $(TERRAFORM_SCENARIOS)
else
	@rm -rf $(COVER_DIR)/terraform && mkdir -p $(COVER_DIR)/terraform
	GOCOVERDIR=$(CURDIR)/$(COVER_DIR)/terraform TERRAFORM_SCHEMA=$(TERRAFORM_SCHEMA) ./test/terraform/run.sh apply $(TERRAFORM_SCENARIOS)
endif
else
	TERRAFORM_SCHEMA=$(TERRAFORM_SCHEMA) ./test/terraform/run.sh $(or $(TERRAFORM_MODE),validate) $(TERRAFORM_SCENARIOS)
endif

# The OCI conformance categories (decision 0015), all on since #227; each was
# switched on as its operations landed, and docs/testing/ci.md lists when.
OCI_TEST_PULL ?= 1
OCI_TEST_PUSH ?= 1
OCI_TEST_CONTENT_DISCOVERY ?= 1
OCI_TEST_CONTENT_MANAGEMENT ?= 1

## oci-conformance: the OCI distribution-spec conformance suite against one -cover server (coverage to cover/oci, reports to oci-report/)
oci-conformance:
	@rm -rf $(COVER_DIR)/oci oci-report && mkdir -p $(COVER_DIR)/oci oci-report
	GOCOVERDIR=$(CURDIR)/$(COVER_DIR)/oci OCI_REPORT_DIR=$(CURDIR)/oci-report \
		OCI_TEST_PULL=$(OCI_TEST_PULL) OCI_TEST_PUSH=$(OCI_TEST_PUSH) \
		OCI_TEST_CONTENT_DISCOVERY=$(OCI_TEST_CONTENT_DISCOVERY) \
		OCI_TEST_CONTENT_MANAGEMENT=$(OCI_TEST_CONTENT_MANAGEMENT) \
		./test/oci/run.sh

## deploy-check: fmt, validate, tflint, trivy, mocked terraform test and the terraform-docs drift check over deploy/ and test/terraform, with pinned tools in .tools/
deploy-check:
	./deploy/check.sh

## jfrog-providers: move the JFrog Terraform providers deploy/artifactweave pins to their latest releases (MODE=check|update|dry-run, default dry-run)
jfrog-providers:
	./deploy/ci/jfrog-providers.sh $(or $(MODE),dry-run)

## deploy-docs: rewrite the terraform-docs sections of the deploy/ READMEs
deploy-docs:
	./deploy/check.sh docs

## capture-aql: refresh internal/artifacts/core/aql/aqltest/testdata with the AQL the pinned jf sends (needs ARTIFACTWEAVE_JF_BIN)
capture-aql:
	./test/acceptance/capture-aql.sh

## cover: merge every cover/* directory and enforce .testcoverage.yml (>=95% total, >=90% per package)
cover:
	@dirs=$$(find $(COVER_DIR) -mindepth 1 -maxdepth 1 -type d ! -name '.merged' | paste -sd, -); \
	if [ -z "$$dirs" ]; then echo "no coverage data; run make test first"; exit 1; fi; \
	rm -rf $(COVER_DIR)/.merged && mkdir -p $(COVER_DIR)/.merged && \
	$(GO) tool covdata merge -i=$$dirs -o=$(COVER_DIR)/.merged && \
	$(GO) tool covdata textfmt -i=$(COVER_DIR)/.merged -o=$(COVER_DIR)/coverage.out && \
	$(GO) tool covdata percent -i=$(COVER_DIR)/.merged
	$(GO) tool go-test-coverage --config=.testcoverage.yml

## vuln: govulncheck (version pinned in go.mod's tool block, kept current with everything else)
vuln:
	$(GO) tool govulncheck ./...

## build: cross-compile every cmd/* binary for each release platform into bin/ (CGO disabled)
# disable_grpc_modules drops the Cloud Storage SDK's gRPC direct-path
# imports, which the HTTP client the gcs backend uses never needs; a client
# links 29 MB instead of 47 MB (decision 0027).
BUILD_TAGS := disable_grpc_modules
build:
	@mkdir -p $(BIN_DIR)
	@for d in $$(find cmd -mindepth 1 -maxdepth 1 -type d); do \
		name=$${d#cmd/}; \
		for p in $(PLATFORMS); do \
			os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
			echo "$$name $$os/$$arch"; \
			CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -tags $(BUILD_TAGS) -ldflags "$(LDFLAGS)" \
				-o $(BIN_DIR)/$$name-$$os-$$arch$$ext ./$$d || exit 1; \
		done; \
	done

## docker: build the container image from the Dockerfile, tagged with the version
docker:
	docker build -t artifactweave:$(VERSION) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) .

## platform-<target>: run a target of a deploy/platform scenario, e.g. make platform-plan SCENARIO=gcp/single-bucket
PLATFORM_DIR := deploy/platform/terraform
platform-%:
	@[ -n "$(SCENARIO)" ] && [ -f $(PLATFORM_DIR)/$(SCENARIO)/Makefile ] || { \
		echo "set SCENARIO to one of: $$(cd $(PLATFORM_DIR) && ls -d */*/Makefile | sed 's|/Makefile||' | tr '\n' ' ')" >&2; exit 1; }
	$(MAKE) -C $(PLATFORM_DIR)/$(SCENARIO) $*

## ci-<target>: run a target of a cloud's bootstrap in deploy/ci, e.g. make ci-plan CLOUD=gcp
CI_DIR := deploy/ci/terraform
ci-%:
	@[ -n "$(CLOUD)" ] && [ -f $(CI_DIR)/$(CLOUD)/Makefile ] || { \
		echo "set CLOUD to one of: $$(cd $(CI_DIR) && ls -d */Makefile | sed 's|/Makefile||' | tr '\n' ' ')" >&2; exit 1; }
	$(MAKE) -C $(CI_DIR)/$(CLOUD) $*

## gcp-<target>: platform-<target> for gcp/single-bucket (the GCS acceptance environment), e.g. make gcp-up
gcp-%:
	$(MAKE) -C $(PLATFORM_DIR)/gcp/single-bucket $*

## azure-<target>: platform-<target> for azure/single-bucket (the Azure acceptance environment), e.g. make azure-up
azure-%:
	$(MAKE) -C $(PLATFORM_DIR)/azure/single-bucket $*

## aws-<target>: platform-<target> for aws/single-bucket (the S3 acceptance environment), e.g. make aws-up
aws-%:
	$(MAKE) -C $(PLATFORM_DIR)/aws/single-bucket $*

## client-recipes: render reviewed client recipes and fingerprint their executable evidence
client-recipes:
	python3 tools/depsync/sync.py
	$(GO) run ./tools/clientrecipes

## capability-inventory: rewrite the capability inventory in canonical form and regenerate capability-gaps.md
capability-inventory:
	$(GO) run ./tools/capabilityinventory

## capability-inventory-sync: create and refresh the rows that sources determine (format and class pairs, operations, parity findings), then regenerate
capability-inventory-sync:
	$(GO) run ./tools/capabilityinventory -sync formats
	$(GO) run ./tools/capabilityinventory -sync operations
	$(GO) run ./tools/capabilityinventory -sync parity
	$(GO) run ./tools/capabilityinventory

## deps-sync: synchronize current dependency references and generated client evidence
deps-sync: client-recipes

## api-ledger: refresh the reviewed operation inventory after reviewing API/routing changes
api-ledger:
	ARTIFACTWEAVE_UPDATE_API_LEDGER=1 $(GO) test ./internal/app -run '^TestAccAPIReliabilityLedger$$' -count=1

## bundle: merge api/src/<service>/*.yaml fragments into api/<service>.openapi.yaml
# Authors edit fragments (one per API family) so families can be written in
# parallel; the bundled file is what codegen and the parity test read.
bundle:
	$(GO) run ./tools/openapi-bundle -src api/src -out api

## generate: bundle the specs, regenerate the strict chi servers, Go clients, 501 stubs and the operation table
# Pinned by version so every developer and CI produce byte-identical output; the
# drift check in verify-generate depends on that.
OAPI_CODEGEN := github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.0
# One service per api/src/<service>/info.yaml; adding a service is a new directory.
SPECS := $(patsubst api/src/%/info.yaml,%,$(wildcard api/src/*/info.yaml))
generate: bundle
	@for s in $(SPECS); do \
		echo "generate $$s"; \
		$(GO) run $(OAPI_CODEGEN) -config api/oapi-server-$$s.yaml api/$$s.openapi.yaml || exit 1; \
		$(GO) run $(OAPI_CODEGEN) -config api/oapi-client-$$s.yaml api/$$s.openapi.yaml || exit 1; \
		$(GO) run ./tools/stubgen internal/platform/gen/$$s/server.gen.go || exit 1; \
	done
	$(GO) run ./tools/optable -api api -out internal/platform/gen/operations/operations.gen.go

## verify-generate: fail if make generate would change the committed generated code
# Outputs owned by make generate; verify-generate checks exactly these paths.
# git diff passes on a pathspec that matches nothing and ignores untracked
# files, so without the two extra checks a moved output would pass unnoticed.
GEN_PATHS := api/*.openapi.yaml internal/platform/gen pkg/client
verify-generate: generate
	@for p in $(GEN_PATHS); do [ -e "$$p" ] || { echo "verify-generate: missing $$p" >&2; exit 1; }; done
	git diff --exit-code -- $(GEN_PATHS)
	@u=$$(git ls-files --others --exclude-standard -- $(GEN_PATHS)); \
	if [ -n "$$u" ]; then echo "verify-generate: untracked generated files:" >&2; echo "$$u" >&2; exit 1; fi

## openapi31-trial: convert a discarded copy of the specs to OpenAPI 3.1, generate, build, test and compare it, and write the results
# The specs here stay 3.0.3 (decision 0002). Each generator and variant runs in
# its own git worktree of HEAD outside the repository, so commit first; the
# results record the versions tried.
OPENAPI31_RESULTS := docs/research/evidence/openapi-3.1-trial.json
openapi31-trial:
	$(GO) run ./tools/openapi31trial run -out $(OPENAPI31_RESULTS)

## openapi31-trial-check: rerun the trial with the versions the committed results record and fail if they differ
openapi31-trial-check:
	$(GO) run ./tools/openapi31trial check -out $(OPENAPI31_RESULTS)

## oracle-fetch: cache JFrog's published OpenAPI blocks under .specoracle (gitignored; test oracle only)
oracle-fetch:
	$(GO) run ./tools/specoracle fetch -cache .specoracle

## oracle-inventory: write api/oracle-inventory.json and docs/research/14-data-model-inventory.md from the cache
oracle-inventory:
	$(GO) run ./tools/specoracle inventory -cache .specoracle -api api

## scaffold: draft a spec fragment from one cached family (make scaffold FAMILY=<slug> SERVICE=<a directory under api/src>)
scaffold:
	@test -n "$(FAMILY)" -a -n "$(SERVICE)" || { echo "usage: make scaffold FAMILY=<cache family> SERVICE=<a directory under api/src>"; exit 1; }
	$(GO) run ./tools/specoracle scaffold -cache .specoracle -family $(FAMILY) -service $(SERVICE) \
		-out api/src/$(SERVICE)/paths-$$(echo $(FAMILY) | sed -E 's/^(artifactory|administration|projects|integrations)-//; s/-api$$//').yaml

## parity: compare api/*.openapi.yaml with the cached JFrog definitions and print the report
parity:
	$(GO) run ./tools/specoracle report -cache .specoracle -api api

## parity-baseline: rewrite api/parity-baseline.json from the current report (review the diff)
parity-baseline:
	$(GO) run ./tools/specoracle baseline -cache .specoracle -api api -update

## gate: local Go checks with both test kinds; native clients and Terraform are separate targets
gate: vet lint test accept-go cover vuln build

.PHONY: deps-sync client-recipes capability-inventory capability-inventory-sync api-ledger jfrog-providers oci-conformance docker bundle oracle-inventory scaffold oracle-fetch parity parity-baseline help init fmt fmt-check lint vet test accept-go accept conan-accept e2e cover vuln build generate verify-generate openapi31-trial openapi31-trial-check gate terraform deploy-check deploy-docs capture-aql
