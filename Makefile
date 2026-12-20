DOCS_PORT ?= 8000

.PHONY: help
help: ## Show the targets.
	@grep -hE '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

.PHONY: docs
docs: ## Live-reloading preview of the docs at http://localhost:$(DOCS_PORT) (needs mdbook).
	@mdbook serve --hostname 127.0.0.1 --port $(DOCS_PORT)

.PHONY: docs-build
docs-build: ## Build the docs site into book/.
	@mdbook build
	@# mdBook copies every non-markdown file under src, spike tooling included.
	@find book -name node_modules -type d -prune -exec rm -rf {} +

.PHONY: diagrams
diagrams: diagrams-xml diagrams-render ## Regenerate img/*.drawio, then render the PNGs.

.PHONY: diagrams-xml
diagrams-xml: ## Write img/*.drawio from scripts/diagrams.py.
	@python3 scripts/diagrams.py

.PHONY: diagrams-render
diagrams-render: ## Render img/*.drawio to <name>.drawio.png (needs draw.io desktop; DRAWIO= to override).
	@scripts/render-diagrams.sh

.PHONY: clean
clean: ## Remove the built site.
	@rm -rf book
