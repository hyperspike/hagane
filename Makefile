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
# What make test-graph runs. CI's test job runs the rest (NON_GRAPH_PKGS), so
# the graph's integration tests don't run twice on one runner; the other
# packages that use the graph's database (graphsvc, server, ...) stay there.
GRAPH_PKGS := ./internal/codeboard/... ./cmd/codeboard/... ./cmd/codeboard-shim/... ./cmd/hags/... ./cmd/hagsd/...
NON_GRAPH_PKGS = $(filter-out $(shell go list $(GRAPH_PKGS)),$(shell go list ./...))
# The tests' PostgreSQL: one long-lived server that every make test on this
# machine shares (pgtest makes a database per test binary and per test), so
# no run starts containers of its own. make test-pg still runs containers.
TEST_PG := hagane-test-pg
TEST_PG_PORT ?= 54330
TEST_DSN := postgres://postgres:test@127.0.0.1:$(TEST_PG_PORT)/postgres?sslmode=disable
# One make test at a time on this machine: concurrent runs from several
# worktrees thrash the CPUs and Docker's memory, and each takes longer than
# waiting its turn. TEST_LOCK= runs without it.
TEST_LOCK ?= $(HOME)/.cache/hagane-test.lock
LOCK := $(if $(shell command -v flock 2>/dev/null),flock,lockf -k)
# On a Mac, keep it awake while the tests run: asleep, they stop, and the
# run takes the sleep's length longer (go test's timeout doesn't count it).
AWAKE := $(if $(shell command -v caffeinate 2>/dev/null),caffeinate -i)
# Packages built and tested at once, and tests at once in each package.
TEST_P ?= 4
TEST_PARALLEL ?= 4
TEST_TIMEOUT ?= 40m
TEST_PKGS ?= ./...
TEST_FLAGS = -p $(TEST_P) -parallel $(TEST_PARALLEL) -timeout $(TEST_TIMEOUT)
RUNNER_ENV = HAGANE_FORGEJO_RUNNER=$(wildcard $(RUNNERS)/forgejo-runner) HAGANE_GITEA_RUNNER=$(wildcard $(RUNNERS)/gitea-runner)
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
test: test-db ## Run the tests (TEST_PKGS, default ./...) on make test-db, one make test on the machine at a time; runners from make runners.
	$(if $(TEST_LOCK),@mkdir -p $(dir $(TEST_LOCK)))
	$(if $(TEST_LOCK),@echo "make test: waiting for any other make test on this machine ($(TEST_LOCK))")
	$(AWAKE) $(if $(TEST_LOCK),$(LOCK) $(TEST_LOCK)) env HAGANE_TEST_DATABASE_URL='$(TEST_DSN)' HAGANE_TEST_REQUIRE_PG=1 $(RUNNER_ENV) \
		go test $(TEST_FLAGS) $(TEST_ARGS) $(TEST_PKGS)

.PHONY: test-db
test-db: ## Start the tests' shared PostgreSQL in Docker on $(TEST_PG_PORT) (fsync off: it holds nothing worth keeping).
	@docker inspect $(TEST_PG) >/dev/null 2>&1 || docker run -d --name $(TEST_PG) -p 127.0.0.1:$(TEST_PG_PORT):5432 \
		-e POSTGRES_PASSWORD=test postgres:18-alpine \
		-c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=1000 >/dev/null
	@docker start $(TEST_PG) >/dev/null
	@until docker exec $(TEST_PG) pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; do sleep 0.5; done

.PHONY: test-db-reset
test-db-reset: ## Remove the tests' shared PostgreSQL (when no make test is running).
	-docker rm -f $(TEST_PG)

# The PostgreSQL majors Hagane supports; make test uses pgtest's default (the newest).
PG_VERSIONS := 17 18

.PHONY: test-pg
test-pg: ## Run the tests on each supported PostgreSQL ($(PG_VERSIONS)).
	@for v in $(PG_VERSIONS); do echo "== PostgreSQL $$v"; \
		env -u HAGANE_TEST_DATABASE_URL HAGANE_TEST_PG_IMAGE=postgres:$$v-alpine HAGANE_TEST_REQUIRE_PG=1 \
		go test $(TEST_FLAGS) $(TEST_PKGS) || exit 1; done

.PHONY: graph-db
graph-db: ## Start the code graph's PostgreSQL (pgvector, pgGraph) in Docker on $(GRAPH_PG_PORT), building its image on first use.
	@docker image inspect $(GRAPH_PG_IMAGE) >/dev/null 2>&1 || docker build -t $(GRAPH_PG_IMAGE) deploy/graph-postgres
	@docker inspect $(GRAPH_PG) >/dev/null 2>&1 || docker run -d --name $(GRAPH_PG) -p 127.0.0.1:$(GRAPH_PG_PORT):5432 \
		-e POSTGRES_USER=codeboard -e POSTGRES_PASSWORD=codeboard-dev -e POSTGRES_DB=codeboard $(GRAPH_PG_IMAGE)
	@until docker exec $(GRAPH_PG) pg_isready -U codeboard -d codeboard >/dev/null 2>&1; do sleep 0.5; done

.PHONY: graph-db-reset
graph-db-reset: ## Remove the code graph's PostgreSQL.
	-docker rm -f $(GRAPH_PG)

.PHONY: airgap-bundle
airgap-bundle: ## Save the images, OSV's advisories and the notices an air-gapped cell needs into OUT (default dist/airgap-<date>), on a connected machine.
	scripts/airgap-bundle.sh

.PHONY: notices check-notices
notices: ## Regenerate docs/licences.csv, docs/licences-reviewer.csv, docs/licences-hags.csv and the third-party notices the binaries embed or ship with (after reviewing a licence change).
	UPDATE=1 scripts/notices.sh

check-notices: ## Fail if what ships (hagane, hagane-reviewer, hags) has a licence not allowed, or one not recorded in docs/licences*.csv (needs npm ci).
	scripts/notices.sh

.PHONY: test-graph
test-graph: graph-db ## Run the code graph's tests, integration included, against make graph-db.
	TEST_DATABASE_URL='$(GRAPH_TEST_DSN)' go test -race -count=1 -timeout $(TEST_TIMEOUT) $(GRAPH_PKGS)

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

# The release image (deploy/image): IMAGE names it, PLATFORMS builds others
# (buildx), PUSH=1 pushes instead of loading. Needs ../gitdb.
IMAGE ?= hagane:dev
PLATFORMS ?=
HAGANE_RELEASE ?= dev
HAGANE_UPGRADES_FROM ?=

.PHONY: image
image: ## Build the release image ghcr.io/hyperspike/hagane (IMAGE, PLATFORMS, PUSH=1, HAGANE_RELEASE, HAGANE_UPGRADES_FROM); needs ../gitdb.
	docker buildx build -f deploy/image/Dockerfile --build-context gitdb=../gitdb \
		--build-arg HAGANE_RELEASE=$(HAGANE_RELEASE) --build-arg HAGANE_UPGRADES_FROM=$(HAGANE_UPGRADES_FROM) \
		$(if $(PLATFORMS),--platform $(PLATFORMS)) $(if $(PUSH),--push,--load) -t $(IMAGE) .

.PHONY: image-postgres
image-postgres: ## Build the CloudNativePG Postgres image (pgvector, pgGraph) forge-operator's Clusters run (IMAGE_PG, PLATFORMS, PUSH=1).
	docker buildx build --target cnpg $(if $(PLATFORMS),--platform $(PLATFORMS)) $(if $(PUSH),--push,--load) \
		-t $(or $(IMAGE_PG),hagane-postgres:18) deploy/graph-postgres

# The Helm chart (deploy/helm/hagane): Hagane alone, on a PostgreSQL, Valkey and gitdb that
# exist already. Its version is the release's, without the v. HELM_SIGN_KEY signs it with the
# key in HELM_KEYRING (a .prov beside the .tgz), which KEYS verifies.
CHART_DIR := deploy/helm/hagane
CHART_VERSION = $(patsubst v%,%,$(HAGANE_RELEASE))
CHART_PACKAGE = dist/hagane-$(CHART_VERSION).tgz
HELM_SIGN_KEY ?=
HELM_KEYRING ?=
HELM_PASSPHRASE_FILE ?=
HELM_SIGN_FLAGS = $(if $(HELM_SIGN_KEY),--sign --key "$(HELM_SIGN_KEY)" --keyring "$(HELM_KEYRING)" $(if $(HELM_PASSPHRASE_FILE),--passphrase-file "$(HELM_PASSPHRASE_FILE)"))
CHART_PAGES_URL ?= https://hyperspike.github.io/hagane

.PHONY: chart-check
chart-check: ## Lint the Helm chart and render it minimal and with every option on (ci/full-values.yaml).
	helm lint $(CHART_DIR) --strict --set baseURL=https://git.example.com --set database.secret=hagane-db
	helm lint $(CHART_DIR) --strict -f $(CHART_DIR)/ci/full-values.yaml
	helm template hagane $(CHART_DIR) --set baseURL=https://git.example.com --set database.secret=hagane-db >/dev/null
	helm template hagane $(CHART_DIR) -f $(CHART_DIR)/ci/full-values.yaml >/dev/null

.PHONY: helm-package
helm-package: ## Package the chart as dist/hagane-<version>.tgz (HAGANE_RELEASE=vX.Y.Z; HELM_SIGN_KEY, HELM_KEYRING, HELM_PASSPHRASE_FILE sign it).
	@case "$(HAGANE_RELEASE)" in dev|"") echo "set HAGANE_RELEASE, e.g. HAGANE_RELEASE=v0.1.0" >&2; exit 1;; esac
	@if [ -n "$(HELM_SIGN_KEY)" ] && [ -z "$(HELM_KEYRING)" ]; then echo "HELM_SIGN_KEY needs HELM_KEYRING" >&2; exit 1; fi
	rm -f $(CHART_PACKAGE).prov
	helm package $(CHART_DIR) --version $(CHART_VERSION) --app-version $(CHART_VERSION) -d dist $(HELM_SIGN_FLAGS)

.PHONY: helm-verify
helm-verify: ## Verify dist/hagane-<version>.tgz's signature against KEYS (HAGANE_RELEASE).
	k=$$(mktemp) && trap 'rm -f "$$k"' EXIT && gpg --dearmor <KEYS >"$$k" && helm verify $(CHART_PACKAGE) --keyring "$$k"

.PHONY: helm-index
helm-index: ## Write the Helm repository GitHub Pages serves into dist/pages, from every release's chart (needs gh).
	scripts/helm-index.sh dist/pages $(CHART_PAGES_URL)

DEMO := docker compose -f deploy/compose/docker-compose.yml

.PHONY: demo
demo: ## The demo stack (Hagane, gitdb, Keycloak, a runner, the code graph) on http://localhost:8090; needs ../gitdb. EMBEDDINGS=1 adds Ollama, for search by meaning.
	$(DEMO) $(if $(EMBEDDINGS),--profile embeddings) up -d --build
	@echo "Hagane is on http://localhost:$${HAGANE_DEMO_PORT:-8090}: sign in with Keycloak as alice, bob or dave, password their login (docs/guides/demo.md)."

.PHONY: demo-down
demo-down: ## Stop the demo stack (V=1 also drops its data).
	$(DEMO) --profile embeddings down $(if $(V),-v)

.PHONY: restore-drill
restore-drill: ## Restore a stack of its own to a cut, reconcile, check what survived, and print the RPO and RTO; needs ../gitdb. KEEP=1 leaves it up.
	deploy/compose/restore-drill.sh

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

# make cli-dist: the version the CLI's archives and packages carry (a
# release's HAGANE_RELEASE, else a development version with the commit), the
# base URL its Homebrew formula downloads from (nothing is uploaded there),
# and the packages' maintainer.
CLI_VERSION ?= $(if $(filter-out dev,$(HAGANE_RELEASE)),$(HAGANE_RELEASE),0.1.0-dev.$(shell git rev-parse --short HEAD))
CLI_DIST_URL ?= https://downloads.hagane.example/hags
CLI_MAINTAINER ?= Hyperspike <packages@hagane.example>

.PHONY: cli-dist
cli-dist: ## Build hags and hagsd for linux and darwin (amd64, arm64) into dist/cli/CLI_VERSION: tarballs, .deb, .rpm, a Homebrew formula under CLI_DIST_URL, SHA256SUMS.
	CLI_VERSION='$(CLI_VERSION)' CLI_DIST_URL='$(CLI_DIST_URL)' CLI_DOWNLOAD_URL='$(CLI_DOWNLOAD_URL)' CLI_MAINTAINER='$(CLI_MAINTAINER)' scripts/cli-dist.sh

.PHONY: build
build: web ## Build bin/hagane, with the SPA, the CLI's bin/hags and bin/hagsd, the reviewer's bin/hagane-reviewer, and the code graph's bin/codeboard and bin/codeboard-shim.
	go build -o bin/hagane ./cmd/hagane
	go build -o bin/hags ./cmd/hags
	go build -o bin/hagsd ./cmd/hagsd
	go build -o bin/hagane-reviewer ./cmd/hagane-reviewer
	go build -o bin/codeboard ./cmd/codeboard
	go build -o bin/codeboard-shim ./cmd/codeboard-shim

.PHONY: build-onnx
build-onnx: web ## Build bin/hagane able to embed in process (HAGANE_ONNX_MODEL_DIR): cgo, the onnx tag, and onnxruntime 1.31's shared library at run time.
	CGO_ENABLED=1 go build -tags onnx -o bin/hagane ./cmd/hagane

.PHONY: docs
docs: ## Build the docs site (needs mdbook).
	$(MAKE) -C docs docs
