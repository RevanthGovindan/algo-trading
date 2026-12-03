# algo-options developer targets. `make help` lists them.
# Release images are built by GitHub Actions and pushed to GHCR; these targets
# are for local development only.

LOCAL_IMAGE := algo-options
LOCAL_TAG   := local
# Point compose at the locally built image instead of GHCR.
LOCAL_ENV   := ALGO_IMAGE=$(LOCAL_IMAGE) ALGO_TAG=$(LOCAL_TAG)

.PHONY: help test image db up down logs status clean

help: ## list targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-8s %s\n", $$1, $$2}'

test: ## vet and run all tests
	go vet ./...
	go test ./...

image: ## build the engine image locally (algo-options:local)
	docker build -t $(LOCAL_IMAGE):$(LOCAL_TAG) .

db: ## LOCAL: start Postgres only
	docker compose up -d postgres

up: image ## LOCAL: start Postgres + engine (stop the server engine first!)
	$(LOCAL_ENV) docker compose --profile engine up -d

down: ## LOCAL: stop the local engine and Postgres
	$(LOCAL_ENV) docker compose --profile engine down

logs: ## LOCAL: follow engine logs
	$(LOCAL_ENV) docker compose logs -f algo

status: image ## LOCAL: run `algo status` in the local image
	$(LOCAL_ENV) docker compose run --rm algo status

clean: ## remove build outputs
	rm -rf bin dist
