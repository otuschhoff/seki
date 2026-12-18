VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.3.1)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all test vet fmt lint build build-linux build-windows clean

all: vet test build

vet:
	go vet ./...
	cd adapters/timeaccess && go vet ./...

test:
	go test -race -shuffle=on ./...
	cd adapters/timeaccess && go test -race -shuffle=on ./...

fmt:
	gofmt -s -w .

lint:
	golangci-lint-report run ./...

build: build-linux build-windows

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/seki ./cmd/seki
	cd adapters/timeaccess && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o ../../bin/TimeAccess-seki ./cmd/TimeAccess-seki

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/seki.exe ./cmd/seki
	cd adapters/timeaccess && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o ../../bin/TimeAccess-seki.exe ./cmd/TimeAccess-seki

clean:
	rm -rf bin/
