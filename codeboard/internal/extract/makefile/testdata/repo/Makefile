# Build settings.
BIN := bin/app
SCRIPTS = scripts
export DATABASE_URL ?= postgres://localhost/dev
export GOFLAGS

include common.mk
-include $(UNKNOWN).mk

.PHONY: all build test lint image docs clean

all: build test ## Build and test everything

# Compiles the app.
build: $(BIN)

$(BIN): go.mod
	go build -o $(BIN) ./cmd/app

test: build
	@echo "db is $$DATABASE_URL" && $(SCRIPTS)/test.sh
	API_TOKEN=$${API_TOKEN:-dev} ./scripts/smoke.sh
	for f in *.go; do echo $$f; done

lint: ## Lint the sources
	$(MAKE) -C sub check
	$(MAKE) build

image:
	docker build -f deploy/Dockerfile .

docs:
	python3 tools/gen_docs.py --out docs

%.o: %.c
	cc -c $<

clean: ; rm -rf bin
