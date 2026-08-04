.PHONY: tidy lint test bench cover fmt vet policy-validate build run clean

APP_NAME = vault-agent
BUILD_DIR = bin

tidy:
	go mod tidy


lint:
	golangci-lint run ./...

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
