.PHONY: help
help: ## Show the targets.
	@grep -hE '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

.PHONY: diagrams
diagrams: diagrams-xml diagrams-render ## Regenerate img/*.drawio, then render the PNGs.

.PHONY: diagrams-xml
diagrams-xml: ## Write img/*.drawio from scripts/diagrams.py.
	@python3 scripts/diagrams.py

.PHONY: diagrams-render
diagrams-render: ## Render img/*.drawio to <name>.drawio.png (needs draw.io desktop; DRAWIO= to override).
	@scripts/render-diagrams.sh
