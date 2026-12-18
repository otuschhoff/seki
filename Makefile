VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.4.0)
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
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/TimeAccess-seki ./adapters/timeaccess/cmd/TimeAccess-seki

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekid.exe ./cmd/sekid
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekictl.exe ./cmd/sekictl
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/TimeAccess-seki.exe ./adapters/timeaccess/cmd/TimeAccess-seki

clean:
	rm -rf bin/
