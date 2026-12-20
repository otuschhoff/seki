VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.5.22)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all test vet fmt lint build build-linux build-windows clean

all: vet test build

vet:
	go vet ./...

test:
	go test -race -shuffle=on ./...

fmt:
	gofmt -s -w .

lint:
	golangci-lint-report run ./...

build: build-linux build-windows

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekid ./cmd/sekid
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekictl ./cmd/sekictl

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekid.exe ./cmd/sekid
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekictl.exe ./cmd/sekictl

clean:
	rm -rf bin/
