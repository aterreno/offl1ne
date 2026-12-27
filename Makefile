BINARY := offl1ne
VERSION := 0.3.1
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test clean install build-all

build:
	go build -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/offl1ne

install:
	go install -ldflags "$(LDFLAGS)" ./cmd/offl1ne

test:
	go test -v -race ./...

# Cross-compile static binaries for Mac and common NAS architectures (x86_64 + ARM64)
build-all:
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-darwin-arm64  ./cmd/offl1ne
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-darwin-amd64  ./cmd/offl1ne
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-amd64   ./cmd/offl1ne
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-arm64   ./cmd/offl1ne

clean:
	rm -rf bin dist
