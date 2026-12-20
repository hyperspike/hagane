# Hagane. `make all` runs the spec pipeline and the tests:
# lint -> bundle -> generate (Go server, Go client, specmeta, MCP, TS) -> test.
BIN := node_modules/.bin
SPEC := spec/openapi.yaml
BUNDLE := dist/openapi.yaml
# Base for breaking-change checks: the bundle as committed on main.
BASE_REF ?= main
TMP := $(or $(TMPDIR),/tmp/)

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
generate: bundle ## Generate everything from the bundle.
	go run ./cmd/specgen
	go tool oapi-codegen -config internal/api/oapi-codegen.yaml $(BUNDLE)
	go tool oapi-codegen -config client/oapi-codegen.yaml $(BUNDLE)
	$(BIN)/openapi-typescript $(BUNDLE) -o web/src/api/schema.d.ts

.PHONY: check-generated
check-generated: generate ## Fail if generated files differ from what is committed (CI).
	git diff --exit-code -- dist internal/api client internal/specmeta mcp web/src/api

.PHONY: test
test: ## Run the server tests (authz, agents, audit, ETags, cursors, validation, CSRF).
	go test ./...

.PHONY: web-check
web-check: node_modules ## Type-check the SPA client against the generated types.
	$(BIN)/tsc -p web --noEmit

.PHONY: breaking
breaking: bundle ## Fail on breaking changes against the bundle on $(BASE_REF) (oasdiff).
	@git show $(BASE_REF):./$(BUNDLE) > $(TMP)hagane-spec-base.yaml
	go tool oasdiff breaking $(TMP)hagane-spec-base.yaml $(BUNDLE) --fail-on ERR

.PHONY: policy
policy: bundle ## Fail if x-permission, x-agent, x-audit, a role or a scope got looser than on $(BASE_REF).
	@git show $(BASE_REF):./$(BUNDLE) > $(TMP)hagane-spec-base.yaml
	@git show $(BASE_REF):./spec/permissions.yaml > $(TMP)hagane-perms-base.yaml
	go run ./cmd/specgen -base $(TMP)hagane-spec-base.yaml -base-permissions $(TMP)hagane-perms-base.yaml

.PHONY: serve
serve: ## Run hagane on :8080 (fixture data until the Postgres store lands).
	go run ./cmd/hagane

.PHONY: build
build: ## Build bin/hagane.
	go build -o bin/hagane ./cmd/hagane

.PHONY: docs
docs: ## Build the docs site (needs mdbook).
	$(MAKE) -C docs docs
