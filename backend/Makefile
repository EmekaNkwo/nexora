.PHONY: test lint cover dev migrate
test:
	go test -race ./...
cover:
	go test -race -coverprofile=cover.out ./internal/... ./pkg/... && go tool cover -func=cover.out | tail -1
lint:
	go vet ./... && (command -v golangci-lint >/dev/null && golangci-lint run || echo "golangci-lint not installed; CI runs it")
dev:
	docker compose -f ../docker-compose.yml up --build
migrate:
	goose -dir internal/store/migrations postgres "$$DATABASE_URL" up
