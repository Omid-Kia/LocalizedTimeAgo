PROJECT_NAME ?= omid-onboarding-go
GOLANGCI_VERSION ?= v2.6.0
PROJECT_BIN_DIR ?= $(CURDIR)/bin

.PHONY: default test lint tidy buildLinux build run clean

default: test

test:
	go vet ./...
	go test -race -covermode=atomic -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

lint:
	@$(PROJECT_BIN_DIR)/golangci-lint --version 2>/dev/null | grep -q $(patsubst v%,%,$(GOLANGCI_VERSION)) || \
		GOBIN=$(PROJECT_BIN_DIR) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)
	$(PROJECT_BIN_DIR)/golangci-lint run ./...

tidy:
	go mod tidy
	git diff --exit-code go.mod go.sum

buildLinux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
		go build -ldflags="-s -w" -o $(PROJECT_NAME) .

build:
	go build -o $(PROJECT_NAME) .

run:
	go run . serve

clean:
	rm -f $(PROJECT_NAME) coverage.out
	rm -rf $(PROJECT_BIN_DIR)
