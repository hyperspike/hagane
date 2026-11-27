IMG ?= ghcr.io/acme/api

image:
	docker build -t ghcr.io/acme/api:latest -f api/Dockerfile api
	docker build -t $(IMG):dev api
