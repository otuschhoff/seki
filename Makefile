VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.6.0)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all test fuzz vet fmt lint lint-diff build build-linux build-windows build-sekiweb build-sekiweb-linux build-sekiweb-windows web-install web-check web-test web-build clean

all: vet test build

vet:
	go vet ./...

test:
	go test -race -shuffle=on ./...

FUZZ_TIME ?= 5s

fuzz:
	go test -fuzz=FuzzDecodeAndRoundTrip -fuzztime=$(FUZZ_TIME) ./termproto
	go test -fuzz=FuzzHandleXMLAndFraming -fuzztime=$(FUZZ_TIME) ./helperxml
	go test -fuzz=FuzzVerifyAndDecodeBytes -fuzztime=$(FUZZ_TIME) ./pcapverify
	go test -fuzz=FuzzParseBookingAndNormalizeArchive -fuzztime=$(FUZZ_TIME) ./adapters/timeaccess
	go test -fuzz=FuzzCharsetCodecs -fuzztime=$(FUZZ_TIME) ./charset
	go test -fuzz=FuzzUnmarshalConfigYAML -fuzztime=$(FUZZ_TIME) ./config

fmt:
	gofmt -s -w .

lint:
	golangci-lint-report run ./...

lint-diff:
	golangci-lint-report run --new-from-rev=HEAD~1 ./...

build: build-linux build-windows

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekid ./cmd/sekid
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekictl ./cmd/sekictl

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekid.exe ./cmd/sekid
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekictl.exe ./cmd/sekictl

build-sekiweb: build-sekiweb-linux build-sekiweb-windows

build-sekiweb-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekiweb ./cmd/sekiweb

build-sekiweb-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sekiweb.exe ./cmd/sekiweb

web-install:
	npm --prefix web/frontend ci

web-check:
	npm --prefix web/frontend run check

web-test:
	npm --prefix web/frontend run test

web-build:
	npm --prefix web/frontend run build

clean:
	rm -rf bin/
