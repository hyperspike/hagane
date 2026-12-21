SHELL := /bin/bash
DATABASE_URL ?= postgres://codeboard:codeboard-dev@127.0.0.1:55432/codeboard?sslmode=disable
TEST_DATABASE_URL ?= postgres://codeboard:codeboard-dev@127.0.0.1:55432/postgres?sslmode=disable
SQLC_VERSION := v1.31.1
# buf runs with go run, not from go.mod's tool block, so its dependencies stay
# out of the server's module graph.
BUF_VERSION := v1.75.0
BUF := go run github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)
OAPI_CODEGEN_VERSION := v2.9.0
OAPI_CODEGEN := go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@$(OAPI_CODEGEN_VERSION)
# The portal's web UI (web/) is embedded with -tags webui once built.
WEBUI_TAGS := $(if $(wildcard internal/webui/dist/index.html),-tags webui,)
# checkov runs from a pinned PyPI release with uv; override CHECKOV to use an
# installed copy.
CHECKOV_VERSION := 3.4.11
CHECKOV ?= uvx --from checkov==$(CHECKOV_VERSION) checkov
# govulncheck runs with go run so it is built by the toolchain in use: a copy
# built by an older Go cannot load newer standard library sources.
GOVULNCHECK_VERSION := v1.10.0
GOVULNCHECK := go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
VULNCHECK_DIR ?= .
export DATABASE_URL TEST_DATABASE_URL

.PHONY: build-ui web-lint docs-screenshots image helm-lint check-alerts secret-scan dev-git-up test-mirror-remote k3d-up k3d-down rollback-drill backup-drill loadtest test-e2e help db-image db-up db-down dev-roles migrate run worker graph-worker build test test-security test-unit eval eval-tokens bench-vector generate check-generate grammars stdlib buf-lint buf-breaking lint gosec vulncheck checkov dev-idp-up dev-idp-down

help: ## List targets
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

db-image: ## Build the PostgreSQL 18 + pgvector + pgGraph image (codeboard-postgres:18)
	docker compose build postgres

db-up: ## Start local PostgreSQL 18 + pgvector + pgGraph (builds the image on first use)
	docker compose up -d --wait

db-down: ## Stop local PostgreSQL and delete its data
	docker compose down -v

build: ## Build bin/codeboard (with the web UI when make build-ui has run) and bin/codeboard-shim
	go build $(WEBUI_TAGS) -o bin/codeboard ./cmd/codeboard
	go build -o bin/codeboard-shim ./cmd/codeboard-shim

build-ui: ## Build the portal web UI (web/) into internal/webui/dist (needs Node, see web/.nvmrc)
	cd web && npm ci --ignore-scripts && npm run build && npm run check:dist

web-lint: ## Lint, type-check and unit-test the web UI
	cd web && npm run lint && npm run typecheck && npm run test

dev-roles: migrate ## Create local login roles cb_app, cb_worker and cb_graph (throwaway passwords from .env.example)
	CODEBOARD_NEW_LOGIN_PASSWORD=cb-app-dev ./bin/codeboard db create-login --role app --user cb_app || true
	CODEBOARD_NEW_LOGIN_PASSWORD=cb-worker-dev ./bin/codeboard db create-login --role worker --user cb_worker || true
	CODEBOARD_NEW_LOGIN_PASSWORD=cb-graph-dev ./bin/codeboard db create-login --role graph --user cb_graph || true

migrate: build ## Apply migrations to DATABASE_URL
	./bin/codeboard migrate

run: build ## Serve MCP on 127.0.0.1:8080 as cb_app (applies migrations first; run make dev-roles once)
	CODEBOARD_APP_DATABASE_URL=$${CODEBOARD_APP_DATABASE_URL:-postgres://cb_app:cb-app-dev@127.0.0.1:55432/codeboard?sslmode=disable} ./bin/codeboard serve --migrate

worker: build ## Run the embedding worker as cb_worker (needs CODEBOARD_OLLAMA_URL; onnx needs bin/codeboard-onnx)
	CODEBOARD_WORKER_DATABASE_URL=$${CODEBOARD_WORKER_DATABASE_URL:-postgres://cb_worker:cb-worker-dev@127.0.0.1:55432/codeboard?sslmode=disable} ./bin/codeboard worker

graph-worker: build ## Run code graph maintenance as cb_graph (run make dev-roles once)
	CODEBOARD_GRAPH_DATABASE_URL=$${CODEBOARD_GRAPH_DATABASE_URL:-postgres://cb_graph:cb-graph-dev@127.0.0.1:55432/codeboard?sslmode=disable} ./bin/codeboard graph worker

test-security: db-up ## Adversarial security suite only
	go test -race -count=1 ./integration/security/

test-e2e: db-up build-ui ## Portal browser tests in Chromium with the built UI (first: cd e2e && npm ci && npx playwright install chromium)
	CODEBOARD_E2E=1 go test -tags webui -count=1 -v -run TestPortalBrowserEndToEnd ./integration/security/

docs-screenshots: db-up build-ui ## Capture the synthetic portal walkthrough (same dependencies as test-e2e)
	CODEBOARD_DOC_SCREENSHOTS=1 go test -tags webui -count=1 -v -run '^TestPortalDocumentationScreenshots$$' ./integration/security/

test-unit: ## Unit tests only (no database)
	go test ./internal/... ./cmd/...

test: db-up ## Unit and integration tests against real PostgreSQL
	go test -race -count=1 ./...

eval: db-up ## Retrieval evaluation (needs CODEBOARD_OLLAMA_URL and CODEBOARD_EVAL_MODELS)
	CODEBOARD_EVAL_OUT=$(CURDIR)/docs/eval go test -count=1 -v -timeout 60m ./integration/eval/

eval-tokens: db-up ## Token benchmark tier 1 (docs/decisions/token-benchmark.md); CODEBOARD_TOKENBENCH_COUNT=api counts with count_tokens
	CODEBOARD_TOKENBENCH=$(CURDIR)/research/tokenbench/codeboard/questions.json \
		CODEBOARD_TOKENBENCH_OUT=$(CURDIR)/docs/eval/token-benchmark-tier1-codeboard.json \
		go test -count=1 -v -timeout 30m -run TestTokenBenchTier1 ./integration/

bench-vector: db-up ## Vector index benchmark; CODEBOARD_VECTOR_BENCH=20000,100000 sets sizes
	CODEBOARD_VECTOR_BENCH=$${CODEBOARD_VECTOR_BENCH:-20000,100000} CODEBOARD_BENCH_OUT=$(CURDIR)/docs/eval/vectorbench-results.json \
		go test -count=1 -v -timeout 120m ./integration/vectorbench/

generate: ## Regenerate sqlc, protobuf/Connect and OpenAPI code (the TypeScript types need web/node_modules)
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION) generate
	$(BUF) generate
	$(OAPI_CODEGEN) -config api/oapi-codegen.yaml api/openapi.yaml
	if [ -d web/node_modules ]; then cd web && npm run gen:api; fi

grammars: ## Rebuild the tree-sitter grammar modules (needs clang with wasm32, tree-sitter CLI, node)
	internal/extract/treesitter/csrc/build.sh

stdlib: ## Rewrite the Go extractor's standard library types from the installed Go toolchain (after a Go upgrade)
	go run ./internal/extract/golang/stdlibgen -o internal/extract/golang/stdlib.bin.gz

check-generate: generate ## Fail if generated code is stale
	git diff --exit-code -- internal/postgres/db internal/rpc/gen internal/portal/apigen web/src/api/schema.d.ts
	@untracked="$$(git ls-files --others --exclude-standard -- internal/postgres/db internal/rpc/gen internal/portal/apigen)"; \
		test -z "$$untracked" || { echo "generated files not committed:"; echo "$$untracked"; exit 1; }

buf-lint: ## Lint the protobuf schemas
	$(BUF) lint

BUF_AGAINST ?= .git\#branch=main
buf-breaking: ## Fail on breaking protobuf changes against BUF_AGAINST (default: main)
	$(BUF) breaking --against '$(BUF_AGAINST)'

lint: buf-lint ## go vet, buf lint and golangci-lint (includes gosec)
	go vet ./...
	golangci-lint run ./...

gosec: ## gosec only, through golangci-lint (rules and exclusions in .golangci.yml)
	golangci-lint run --enable-only gosec ./...

vulncheck: ## govulncheck with call traces over VULNCHECK_DIR (default: this module); queries vuln.go.dev
	cd $(VULNCHECK_DIR) && $(GOVULNCHECK) -show traces ./...

# The chart needs values to render, so checkov scans the rendered manifests.
checkov: ## checkov over the Dockerfiles, GitHub Actions and the rendered Helm chart (needs uv and helm)
	$(CHECKOV) --config-file .checkov.yaml -d . --framework dockerfile github_actions
	@mkdir -p bin/checkov-helm
	helm template t deploy/helm/codeboard -f deploy/helm/codeboard/ci/solo-values.yaml > bin/checkov-helm/solo.yaml
	helm template t deploy/helm/codeboard -f deploy/helm/codeboard/ci/full-values.yaml > bin/checkov-helm/full.yaml
	$(CHECKOV) --config-file .checkov.yaml -d bin/checkov-helm --framework kubernetes

dev-idp-up: ## Start the disposable Keycloak + Dex stack for SSO development
	./deploy/dev-idp/setup.sh
	docker compose -f deploy/dev-idp/compose.yaml up -d --wait

dev-idp-down: ## Stop the dev IdP stack
	docker compose -f deploy/dev-idp/compose.yaml down

IMAGE ?= codeboard:dev
PROMETHEUS_IMAGE := prom/prometheus:v3.5.0

image: ## Build the container image ($(IMAGE))
	docker build --build-arg VERSION=$$(git describe --tags --always --dirty) -t $(IMAGE) .

helm-lint: ## Lint and render the chart (solo and all-features values)
	helm lint deploy/helm/codeboard --strict -f deploy/helm/codeboard/ci/solo-values.yaml
	helm lint deploy/helm/codeboard --strict -f deploy/helm/codeboard/ci/full-values.yaml
	helm template t deploy/helm/codeboard -f deploy/helm/codeboard/ci/full-values.yaml >/dev/null
	python3 deploy/helm/codeboard/ci/test_ingress.py

check-alerts: ## Validate and unit-test the example alert rules with promtool (Docker)
	docker run --rm -v $(CURDIR)/deploy:/deploy -w /deploy/observability --entrypoint promtool $(PROMETHEUS_IMAGE) \
		check rules ../helm/codeboard/files/prometheus-rules.yaml
	docker run --rm -v $(CURDIR)/deploy:/deploy -w /deploy/observability --entrypoint promtool $(PROMETHEUS_IMAGE) \
		test rules alerts-test.yaml

secret-scan: ## Scan the working tree and git history for secrets (gitleaks)
	gitleaks dir . --redact --no-banner
	gitleaks git . --redact --no-banner

dev-git-up: ## Start the disposable Gitea (HTTPS + SSH) for mirror tests
	./deploy/dev-git/setup.sh

test-mirror-remote: ## Authenticated SSH and HTTPS mirror tests against the dev Gitea
	CODEBOARD_MIRROR_TEST_ENV=$(CURDIR)/deploy/dev-git/.local/env go test -count=1 -v -run 'TestMirror(HTTPS|SSH)' ./internal/mirror/

k3d-up: ## Disposable k3d cluster with Traefik, PostgreSQL and Keycloak (never touches other contexts)
	./deploy/dev-k3d/setup.sh

k3d-down: ## Delete the disposable k3d cluster
	k3d cluster delete cb-dev

rollback-drill: ## Upgrade/rollback/bad-migration drill on the k3d cluster
	./deploy/dev-k3d/rollback-drill.sh

backup-drill: ## pgBackRest restore drill in throwaway containers
	./deploy/backup/drill.sh

loadtest: ## Build the load-test tool (see docs/operations/load-test-report.md)
	go build -o bin/loadtest ./loadtest


.PHONY: build-onnx test-onnx

build-onnx: ## Build bin/codeboard-onnx with the in-process ONNX embedding provider (cgo; see docs/decisions/local-embeddings.md)
	CGO_ENABLED=1 go build -tags onnx -o bin/codeboard-onnx ./cmd/codeboard

test-onnx: ## ONNX provider tests (needs CODEBOARD_TEST_ONNX_MODEL_DIR and CODEBOARD_ONNXRUNTIME_LIB)
	CGO_ENABLED=1 go test -tags onnx -race -count=1 ./internal/embeddings/ ./cmd/codeboard/
