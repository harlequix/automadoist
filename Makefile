.PHONY: test lint ci build

test:
	go test -v ./...

lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run

ci: lint test

build:
	go build -o automadoist .
