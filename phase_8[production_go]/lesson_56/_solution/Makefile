# Lines below a target must begin with a TAB, not with spaces.

export TEST_DATABASE_URL ?= postgres://learn:learn@localhost:5435/learn

SERVICES := ./internal/shop ./internal/auth ./internal/logging ./internal/httpapi
SQLC     := podman run --rm -v .:/src:Z -w /src docker.io/sqlc/sqlc:1.32.0

.PHONY: help
help: ## Show this list
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "make %-10s %s\n", $$1, $$2 }' Makefile

.PHONY: check
check: tidy lint cover test generated ## Everything that must be fine before a commit

.PHONY: fmt
fmt: ## Format the code and sort the imports
	golangci-lint fmt

.PHONY: lint
lint: ## Look for mistakes without running anything
	golangci-lint run

.PHONY: tidy
tidy: ## Is go.mod complete, with nothing unused?
	go mod tidy -diff

.PHONY: cover
cover: ## Unit tests: no database, race detector, at least 80% per service
	@go test -race -cover $(SERVICES) | awk '{ print } /FAIL/ { bad = 1 } \
		match($$0, /[0-9.]+%/) && substr($$0, RSTART) + 0 < 80 { print "  ^ less than 80%"; bad = 1 } \
		END { exit bad }'

.PHONY: test
test: db ## All tests, with PostgreSQL
	go test -tags integration -timeout 2m ./...

.PHONY: run
run: db ## Run the shop with the settings in .env
	@test -f .env || cp .env.example .env
	set -a; . ./.env; set +a; go run ./cmd/shopapi migrate && go run ./cmd/shopapi

.PHONY: db
db: ## Start the test database, if it isn't running
	@podman container exists shop-test-db || podman run -d --rm --name shop-test-db \
		-e POSTGRES_USER=learn -e POSTGRES_PASSWORD=learn \
		-p 127.0.0.1:5435:5432 --tmpfs /var/lib/postgresql \
		docker.io/library/postgres:18 -c fsync=off -c deadlock_timeout=50ms
	@for i in $$(seq 100); do \
		podman exec shop-test-db pg_isready -q -h 127.0.0.1 && exit 0; sleep 0.2; \
	done; echo "the test database doesn't start"; exit 1

.PHONY: db-stop
db-stop: ## Stop the test database
	podman stop shop-test-db

.PHONY: generate
generate: ## Write internal/postgres/db again from the SQL
	go generate ./...

.PHONY: generated
generated: ## Does the generated code still belong to the SQL?
	$(SQLC) diff

.PHONY: vuln
vuln: ## Known security holes in Go and in our dependencies
	go tool govulncheck ./...

.PHONY: build
build: ## Build bin/shopapi
	go build -o bin/shopapi ./cmd/shopapi
