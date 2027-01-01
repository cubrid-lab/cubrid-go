.PHONY: test lint fmt vet integration clean check security check-all clean-all doctor try csql docker-down

# Run unit tests (short mode, no integration)
test:
	go test -v -short ./...
	cd dialector && go test -short ./...

# Run tests with coverage
test-cov:
	go test -v -short -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

# Run integration tests (requires CUBRID)
integration:
	go test -v -run Integration ./...

# Run go vet (the GORM dialector is a separate module)
vet:
	go vet ./...
	cd dialector && go vet ./...

# Run golangci-lint (if installed)
lint: vet
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run; else echo "golangci-lint not installed, skipping"; fi

# Format code
fmt:
	gofmt -w .

# Clean build artifacts
clean:
	rm -f coverage.out

# Full check
check: fmt vet test

# Security scan
security:
	@if command -v govulncheck >/dev/null 2>&1; then govulncheck ./...; else echo "govulncheck not installed, skipping"; fi

# Full check (all quality gates)
check-all: fmt vet lint security test

# Clean all artifacts
clean-all: clean
	rm -rf dist/ bin/

# Doctor check (verify tool availability)
doctor:
	@echo "=== Go Environment ==="
	@go version
	@echo ""
	@echo "=== Tools ==="
	@which golangci-lint > /dev/null 2>&1 && echo "✓ golangci-lint" || echo "✗ golangci-lint (optional)"
	@which govulncheck > /dev/null 2>&1 && echo "✓ govulncheck" || echo "✗ govulncheck (optional: go install golang.org/x/vuln/cmd/govulncheck@latest)"

# Local CUBRID in Docker. CUBRID_TEST_PORT and CUBRID_VERSION choose the port and the image.
CUBRID_TEST_PORT ?= 33000
LAB_COMPOSE = CUBRID_TEST_PORT=$(CUBRID_TEST_PORT) docker compose
CSQL = $(LAB_COMPOSE) exec -T --user cubrid cubrid csql -u dba testdb
# Pass SQL on as typed: without $(value) and unexport, Make would expand "$(...)" in the
# statement and could run it as a command on this machine.
export LAB_SQL = $(value SQL)
unexport SQL

try: ## Start CUBRID in Docker, wait until it answers and run a first query
	$(LAB_COMPOSE) up -d --wait
	@$(CSQL) -c "SELECT VERSION()"

csql: ## Open CUBRID's own SQL shell, or run one statement with SQL="..."
ifdef SQL
	@$(CSQL) -c "$$LAB_SQL"
else
	@$(LAB_COMPOSE) exec --user cubrid cubrid csql -u dba testdb
endif

docker-down: ## Stop CUBRID and keep the data
	$(LAB_COMPOSE) down
