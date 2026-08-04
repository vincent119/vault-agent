.PHONY: tidy lint lint-version test bench cover fmt vet policy-validate build run clean

APP_NAME = vault-agent
BUILD_DIR = bin
GOLANGCI_LINT ?= golangci-lint
GOLANGCI_LINT_VERSION := $(shell cat .golangci-lint-version)

tidy:
	go mod tidy


lint: lint-version
	$(GOLANGCI_LINT) run --config .golangci.yml ./...

lint-version:
	@command -v "$(GOLANGCI_LINT)" >/dev/null 2>&1 || { \
		printf '找不到 golangci-lint 執行檔：%s\n' "$(GOLANGCI_LINT)"; \
		exit 1; \
	}
	@actual_version="v$$($(GOLANGCI_LINT) version --short 2>/dev/null)" || { \
		printf '無法讀取 golangci-lint 版本：%s\n' "$(GOLANGCI_LINT)"; \
		exit 1; \
	}; \
	if [ "$$actual_version" != "$(GOLANGCI_LINT_VERSION)" ]; then \
		printf 'golangci-lint 版本不符：預期 %s，實際 %s\n' "$(GOLANGCI_LINT_VERSION)" "$$actual_version"; \
		exit 1; \
	fi

test:
	go test -race -count=1 ./...

bench:
	go test -run=NONE -bench=. -benchmem ./...

cover:
	go test -cover ./...

cover-html:
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out

fmt:
	go fmt ./...

vet:
	go vet ./...

policy-validate:
	go run ./cmd/$(APP_NAME)/ policy validate --file configs/policy.sample.yaml
	go run ./cmd/$(APP_NAME)/ policy validate --dir configs/policies

build:
	go build -o $(BUILD_DIR)/$(APP_NAME) ./cmd/$(APP_NAME)/

run:
	go run ./cmd/$(APP_NAME)/

clean:
	rm -rf $(BUILD_DIR) coverage.out
