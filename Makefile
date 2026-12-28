BINARY := bin/mcp-gate
VERSION ?= 0.1.0
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build build-static build-linux-amd64 build-windows-amd64 test vet lint docs-lint fmt fmt-check bench bench-baseline clean

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/mcp-gate

build-static:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS) -extldflags '-static'" -o $(BINARY) ./cmd/mcp-gate

build-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/mcp-gate-linux-amd64 ./cmd/mcp-gate

build-windows-amd64:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/mcp-gate-windows-amd64.exe ./cmd/mcp-gate

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

lint:
	golangci-lint run ./...

docs-lint:
	go run ./scripts/docslint

fmt:
	golangci-lint fmt ./...

fmt-check:
	@diff=$$(golangci-lint fmt --diff ./...); if [ -n "$$diff" ]; then echo "$$diff"; exit 1; fi

bench:
	go test -bench=. -benchmem ./internal/bench/...

bench-baseline:
	MCP_GATE_UPDATE_BASELINE=1 go test -count=1 -run TestGenerateBaselineReport ./internal/bench/...

clean:
	rm -rf bin dist
