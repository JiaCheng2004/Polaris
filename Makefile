# The usual commands. Checks of more than a line or two are scripts in scripts/ci, and
# scripts/tool.sh pins the Go tools. The workflows run the same targets.

CONFIG ?= ./config/polaris.yaml
STACK ?= local
PYTHON ?= python3
COVERAGE_MIN ?= 85
export PYTHON COVERAGE_MIN

# What `polaris --version` prints. Releases and images set the same three variables.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell git show --no-patch --format=%cI HEAD 2>/dev/null || echo unknown)
BUILD := CGO_ENABLED=0 go build -trimpath -o ./bin/polaris \
	-ldflags "-X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILD_DATE)"
IMAGE := docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE)

.DEFAULT_GOAL := help
# Many checks install packages or start servers, so they take turns also with make -j.
.NOTPARALLEL:
.PHONY: $(shell sed -nE 's/^([a-z][a-z-]*):.*/\1/p' $(firstword $(MAKEFILE_LIST)))

help: ## Show the commands
	@awk 'BEGIN { FS = ":.*## " } \
		/^##@ / { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } \
		/^[a-z-]+:.*## / { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)
	@printf '\nSettings: CONFIG=%s STACK=%s (local, dev or prod)\n' '$(CONFIG)' '$(STACK)'

##@ Develop
run: ## Run the gateway from source
	go run ./cmd/polaris --config $(CONFIG)

build: ## Build ./bin/polaris
	$(BUILD) ./cmd/polaris

build-console: ## Build ./bin/polaris with the administrative console in it
	./scripts/build-console.sh
	$(BUILD) -tags console ./cmd/polaris

migrate: ## Bring the database up to date
	go run ./cmd/polaris --config $(CONFIG) --migrate

verify-models: ## Show which models the configuration offers
	go run ./cmd/polaris --config $(CONFIG) --verify-models

test: ## Run all tests with the race detector
	go test -count=1 -race ./...

lint: ## Check style, format and security of the Go code
	./scripts/tool.sh golangci-lint run ./...

fmt: ## Format the Go code
	./scripts/tool.sh golangci-lint fmt ./...

bench: ## Run the benchmarks
	go test -run '^$$' -bench . -benchmem ./internal/gateway ./internal/gateway/responsecache ./internal/guardrails \
		./internal/jsonstrict ./internal/routing ./internal/semcache

##@ Check
check: ## Run all static checks
check: toolchain-check tidy-check requirements-check workflow-check release-config-check lint doc-check \
	secret-check vulnerability-check reuse-check license-check contracts examples-check

coverage: ## Run all tests, and fail if they cover too little
	./scripts/ci/coverage.sh

contracts: ## Check the API contracts, the configuration and the generated SDK types
contracts: openapi-lint asyncapi-lint config-check sdk-drift-check
	go test -count=1 ./internal/contracttest ./tests/contract

integration: ## Run the integration tests with PostgreSQL, Valkey and S3 in Docker
	./scripts/ci/integration.sh

verify: ## Run everything that a release has to pass
verify: check release-repro-check coverage integration sdk-ts web-console docs-build build build-console \
	stack-check production-smoke docker-smoke

##@ Docker
docker-build: ## Build the images polaris:dev, polaris:dev-console and polaris-console:dev
	$(IMAGE) --file deployments/Dockerfile --tag polaris:dev .
	$(IMAGE) --file deployments/Dockerfile --target console --tag polaris:dev-console .
	$(IMAGE) --file web/console/Dockerfile --tag polaris-console:dev .

compose-up: ## Start a stack; stack-down, stack-logs, stack-ps and stack-restart exist, too
compose-up: stack-up
stack-%:
	./scripts/stack.sh $* $(STACK)

##@ Providers (needs their keys, and costs money)
live-smoke: ## Call the models of the configured providers
	POLARIS_LIVE_SMOKE=1 go test -count=1 -timeout 60m -run '^TestLiveSmoke$$' -v ./tests/e2e

load-check: ## Run the load test
	POLARIS_LOAD_CHECK=1 go test -count=1 -timeout 60m -run '^TestLoadCheck$$' -v ./tests/e2e

# The single checks, which the targets above and the workflows combine.
toolchain-check:
	./scripts/ci/toolchain.sh

tidy-check:
	go mod tidy -diff

requirements-check:
	./scripts/ci/requirements.sh

workflow-check:
	./scripts/ci/workflows.sh

release-config-check:
	./scripts/tool.sh goreleaser check

release-repro-check:
	./scripts/ci/release-archives.sh

secret-check:
	./scripts/ci/secrets.sh

vulnerability-check:
	./scripts/ci/vulnerabilities.sh

reuse-check:
	./scripts/ci/reuse.sh

license-check:
	./scripts/ci/licenses.sh

doc-check:
	./scripts/tool.sh revive -config .revive-doc.toml -set_exit_status ./pkg/client/...

docs-build:
	./scripts/ci/docs.sh

openapi-lint:
	./scripts/tool.sh vacuum lint -r .vacuum.yaml --fail-severity warn --min-score 100 spec/openapi/polaris.v1.yaml

asyncapi-lint:
	./scripts/ci/asyncapi.sh

config-check:
	go test -count=1 ./internal/config ./internal/pricing ./internal/provider/catalog
	./scripts/ci/config.sh

sdk-drift-check:
	./scripts/ci/sdk-drift.sh

examples-check:
	./scripts/ci/examples.sh

sdk-ts:
	./scripts/ci/sdk.sh

web-console:
	./scripts/ci/console.sh

stack-check:
	./scripts/ci/compose.sh

production-smoke:
	./scripts/ci/production-smoke.sh

docker-smoke: docker-build
	./scripts/ci/image-smoke.sh polaris:dev 65532 8080=/health
	./scripts/ci/image-smoke.sh polaris:dev-console 65532 8080=/health 8081=/ 8081=/legal/THIRD_PARTY_NOTICES.txt
	./scripts/ci/image-smoke.sh polaris-console:dev 101 8080=/ 8080=/legal/THIRD_PARTY_NOTICES.txt
