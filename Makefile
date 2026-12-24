# Hagane. `make all` runs the spec pipeline and the tests:
# lint -> bundle -> generate (Go server, Go client, specmeta, MCP, TS) -> test.
BIN := node_modules/.bin
SPEC := spec/openapi.yaml
BUNDLE := dist/openapi.yaml
# Base for breaking-change checks: the bundle as committed on main.
BASE_REF ?= main
TMP := $(or $(TMPDIR),/tmp/)
# Build tools with heavy dependency trees (sqlc) live in their own module.
GOTOOL := go tool -modfile=tools/go.mod
# The development database: make dev-db, then make serve.
DEV_PG := hagane-dev-pg
DEV_PG_PORT ?= 54329
DEV_OWNER_DSN := postgres://postgres:dev@127.0.0.1:$(DEV_PG_PORT)/hagane?sslmode=disable
DEV_APP_DSN := postgres://hagane_app:dev@127.0.0.1:$(DEV_PG_PORT)/hagane?sslmode=disable
# The code graph's database (from Codeboard): PostgreSQL 18 with pgvector and
# pgGraph, built from deploy/graph-postgres. Its integration tests read
# TEST_DATABASE_URL and skip without it.
GRAPH_PG := hagane-graph-pg
GRAPH_PG_IMAGE := hagane-graph-postgres:18
GRAPH_PG_PORT ?= 55432
GRAPH_TEST_DSN := postgres://codeboard:codeboard-dev@127.0.0.1:$(GRAPH_PG_PORT)/postgres?sslmode=disable
# Stock Actions runners, for TestRealRunners only (never shipped; forgejo-runner is GPL).
RUNNERS := $(CURDIR)/bin/runners
FORGEJO_RUNNER_VERSION := v13.3.0
GITEA_RUNNER_VERSION := v1.0.8

.PHONY: all
all: lint generate test web-check

.PHONY: help
help: ## Show the targets.
	@grep -hE '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

node_modules: package.json package-lock.json
	npm ci --ignore-scripts
	@touch node_modules

.PHONY: lint
lint: node_modules ## Lint the spec (Redocly, with the forge rules in redocly.yaml).
	$(BIN)/redocly lint $(SPEC)

.PHONY: bundle
bundle: node_modules ## Bundle spec/ into one file, dist/openapi.yaml.
	$(BIN)/redocly bundle $(SPEC) -o $(BUNDLE)

.PHONY: generate
generate: bundle ## Generate everything from the bundle, and the sqlc queries.
	go run ./cmd/specgen
	go tool oapi-codegen -config internal/api/oapi-codegen.yaml $(BUNDLE)
	go tool oapi-codegen -config client/oapi-codegen.yaml $(BUNDLE)
	$(BIN)/openapi-typescript $(BUNDLE) -o web/src/api/schema.d.ts
	node web/scripts/gen.mjs
	$(GOTOOL) sqlc generate
	$(GOTOOL) sqlc vet
	$(GOTOOL) buf generate
	$(GOTOOL) buf generate --template buf.gen.codeboard.yaml
	$(GOTOOL) buf generate --template buf.gen.search.yaml

.PHONY: check-generated
check-generated: generate ## Fail if generated files differ from what is committed (CI).
	git diff --exit-code -- dist internal/api client internal/specmeta internal/store/db mcp web/src/api web/src/styles/tokens.css web/src/icons.gen.ts internal/actions/gen internal/codeboard/postgres/db internal/codeboard/rpc/gen internal/searchidx/gen

.PHONY: test
test: ## Run the tests. PostgreSQL comes from Docker (testcontainers) or HAGANE_TEST_DATABASE_URL; runners from make runners.
	HAGANE_FORGEJO_RUNNER=$(wildcard $(RUNNERS)/forgejo-runner) HAGANE_GITEA_RUNNER=$(wildcard $(RUNNERS)/gitea-runner) go test ./...

# The PostgreSQL majors Hagane supports; make test uses pgtest's default (the newest).
PG_VERSIONS := 17 18

.PHONY: test-pg
test-pg: ## Run the tests on each supported PostgreSQL ($(PG_VERSIONS)).
	@for v in $(PG_VERSIONS); do echo "== PostgreSQL $$v"; \
		HAGANE_TEST_PG_IMAGE=postgres:$$v-alpine go test ./... || exit 1; done

.PHONY: graph-db
graph-db: ## Start the code graph's PostgreSQL (pgvector, pgGraph) in Docker on $(GRAPH_PG_PORT), building its image on first use.
	@docker image inspect $(GRAPH_PG_IMAGE) >/dev/null 2>&1 || docker build -t $(GRAPH_PG_IMAGE) deploy/graph-postgres
	@docker inspect $(GRAPH_PG) >/dev/null 2>&1 || docker run -d --name $(GRAPH_PG) -p 127.0.0.1:$(GRAPH_PG_PORT):5432 \
		-e POSTGRES_USER=codeboard -e POSTGRES_PASSWORD=codeboard-dev -e POSTGRES_DB=codeboard $(GRAPH_PG_IMAGE)
	@until docker exec $(GRAPH_PG) pg_isready -U codeboard -d codeboard >/dev/null 2>&1; do sleep 0.5; done

.PHONY: graph-db-reset
graph-db-reset: ## Remove the code graph's PostgreSQL.
	-docker rm -f $(GRAPH_PG)

.PHONY: test-graph
test-graph: graph-db ## Run the code graph's tests, integration included, against make graph-db.
	TEST_DATABASE_URL='$(GRAPH_TEST_DSN)' go test -race -count=1 ./internal/codeboard/... ./cmd/codeboard/... ./cmd/codeboard-shim/...

.PHONY: grammars
grammars: ## Rebuild the code graph's tree-sitter grammar modules (needs clang with wasm32, the tree-sitter CLI and node).
	internal/codeboard/extract/treesitter/csrc/build.sh

.PHONY: stdlib
stdlib: ## Rewrite the Go extractor's standard library types from the installed Go toolchain (after a Go upgrade).
	go run ./internal/codeboard/extract/golang/stdlibgen -o internal/codeboard/extract/golang/stdlib.bin.gz

PROMETHEUS_IMAGE := prom/prometheus:v3.5.0

.PHONY: check-alerts
check-alerts: ## Validate and unit-test the example alert rules (Hagane's and the code graph's) with promtool (Docker).
	docker run --rm -v $(CURDIR)/deploy/observability:/rules -w /rules --entrypoint promtool $(PROMETHEUS_IMAGE) check rules codeboard-rules.yaml hagane-rules.yaml
	docker run --rm -v $(CURDIR)/deploy/observability:/rules -w /rules --entrypoint promtool $(PROMETHEUS_IMAGE) test rules codeboard-rules-test.yaml
	docker run --rm -v $(CURDIR)/deploy/observability:/rules -w /rules --entrypoint promtool $(PROMETHEUS_IMAGE) test rules hagane-rules-test.yaml

.PHONY: runners
runners: ## Build forgejo-runner and gitea-runner into bin/runners, for the Actions tests.
	GOBIN=$(RUNNERS)/forgejo go install code.forgejo.org/forgejo/runner/v13@$(FORGEJO_RUNNER_VERSION)
	mv $(RUNNERS)/forgejo/runner $(RUNNERS)/forgejo-runner
	GOBIN=$(RUNNERS)/gitea go install gitea.com/gitea/runner@$(GITEA_RUNNER_VERSION)
	mv $(RUNNERS)/gitea/runner $(RUNNERS)/gitea-runner
	rmdir $(RUNNERS)/forgejo $(RUNNERS)/gitea

DEMO := docker compose -f deploy/compose/docker-compose.yml

.PHONY: demo
demo: ## The demo stack (Hagane, gitdb, Keycloak, a runner, the code graph) on http://localhost:8090; needs ../gitdb. EMBEDDINGS=1 adds Ollama, for search by meaning.
	$(DEMO) $(if $(EMBEDDINGS),--profile embeddings) up -d --build
	@echo "Hagane is on http://localhost:$${HAGANE_DEMO_PORT:-8090}: sign in with Keycloak as alice, bob or dave, password their login (docs/guides/demo.md)."

.PHONY: demo-down
demo-down: ## Stop the demo stack (V=1 also drops its data).
	$(DEMO) --profile embeddings down $(if $(V),-v)

.PHONY: web-check
web-check: node_modules ## Type-check the SPA, run its unit tests, and insert HTML only in SafeHtml.vue.
	$(BIN)/vue-tsc -p web --noEmit
	$(BIN)/tsc --noEmit --strict --skipLibCheck false web/src/api/schema.d.ts
	node --test 'web/src/**/*.test.ts'
	@! grep -rnE --include='*.vue' --include='*.ts' 'v-html|innerHTML|outerHTML|insertAdjacentHTML|document\.write' web/src | grep -v '^web/src/components/SafeHtml.vue:' \
		|| { echo 'HTML is inserted only in SafeHtml.vue (docs/research/ui-security.md §2.2)'; exit 1; }

.PHONY: web
web: node_modules ## Build the SPA into web/dist, which the hagane binary embeds.
	$(BIN)/vite build --config web/vite.config.ts
	@touch web/dist/.keep

.PHONY: web-dev
web-dev: node_modules ## Vite on 127.0.0.1:5173, proxying to `make serve`, as the fixture's alice (HAGANE_DEV_SESSION).
	HAGANE_DEV_SESSION=$(or $(HAGANE_DEV_SESSION),sess-alice) $(BIN)/vite --config web/vite.config.ts

.PHONY: breaking
breaking: bundle ## Fail on breaking changes against the bundle on $(BASE_REF) (oasdiff).
	@git show $(BASE_REF):./$(BUNDLE) > $(TMP)hagane-spec-base.yaml
	go tool oasdiff breaking $(TMP)hagane-spec-base.yaml $(BUNDLE) --fail-on ERR

.PHONY: proto-breaking
proto-breaking: ## Fail if the runner protocol changed incompatibly against $(BASE_REF) (buf).
	@if git cat-file -e $(BASE_REF):buf.yaml 2>/dev/null; then $(GOTOOL) buf breaking --against '.git#ref=$(BASE_REF)'; fi

.PHONY: policy
policy: bundle ## Fail if x-permission, x-agent, x-audit, a role or a scope got looser than on $(BASE_REF).
	@git show $(BASE_REF):./$(BUNDLE) > $(TMP)hagane-spec-base.yaml
	@git show $(BASE_REF):./spec/permissions.yaml > $(TMP)hagane-perms-base.yaml
	go run ./cmd/specgen -base $(TMP)hagane-spec-base.yaml -base-permissions $(TMP)hagane-perms-base.yaml

.PHONY: dev-db
dev-db: ## Start a development PostgreSQL in Docker on $(DEV_PG_PORT).
	@docker inspect $(DEV_PG) >/dev/null 2>&1 || docker run -d --name $(DEV_PG) -p 127.0.0.1:$(DEV_PG_PORT):5432 \
		-e POSTGRES_PASSWORD=dev -e POSTGRES_DB=hagane postgres:18-alpine
	@until docker exec $(DEV_PG) pg_isready -U postgres -d hagane >/dev/null 2>&1; do sleep 0.5; done
	HAGANE_MIGRATE_DATABASE_URL='$(DEV_OWNER_DSN)' go run ./cmd/hagane migrate
	@docker exec $(DEV_PG) psql -qU postgres -d hagane -c "ALTER ROLE hagane_app LOGIN PASSWORD 'dev'"

.PHONY: dev-db-reset
dev-db-reset: ## Remove the development PostgreSQL.
	-docker rm -f $(DEV_PG)

.PHONY: serve
serve: dev-db ## Run hagane on :8080 against the dev database, seeding the fixture on first run.
	@if docker exec $(DEV_PG) psql -tAU postgres -d hagane -c "SELECT 1 FROM enterprises LIMIT 1" | grep -q 1; then \
		HAGANE_DATABASE_URL='$(DEV_APP_DSN)' go run ./cmd/hagane serve; else \
		HAGANE_MIGRATE_DATABASE_URL='$(DEV_OWNER_DSN)' HAGANE_DATABASE_URL='$(DEV_APP_DSN)' go run ./cmd/hagane serve -fixture; fi

.PHONY: build
build: web ## Build bin/hagane, with the SPA, and the code graph's bin/codeboard and bin/codeboard-shim.
	go build -o bin/hagane ./cmd/hagane
	go build -o bin/codeboard ./cmd/codeboard
	go build -o bin/codeboard-shim ./cmd/codeboard-shim

.PHONY: build-onnx
build-onnx: web ## Build bin/hagane able to embed in process (HAGANE_ONNX_MODEL_DIR): cgo, the onnx tag, and onnxruntime 1.31's shared library at run time.
	CGO_ENABLED=1 go build -tags onnx -o bin/hagane ./cmd/hagane

.PHONY: docs
docs: ## Build the docs site (needs mdbook).
	$(MAKE) -C docs docs
