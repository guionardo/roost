GO ?= go

.PHONY: fmt fix vet test check build armv7 hooks visual

fmt:            ## Format all Go code
	gofmt -w .

fix:            ## Apply Go modernization fixes
	$(GO) fix ./...

vet:            ## Static analysis
	$(GO) vet ./...

test:           ## Run the test suite
	$(GO) test ./...

check: fmt fix vet test ## Everything the pre-commit hook runs

build:          ## Build both binaries
	$(GO) build -o roost ./cmd/server
	$(GO) build -o roost-agent ./cmd/agent

armv7:          ## Low-spec server build (NanoPi NEO Air)
	GOOS=linux GOARCH=arm GOARM=7 $(GO) build -ldflags="-s -w" -o roost ./cmd/server

hooks:          ## Point git at the versioned hooks
	git config core.hooksPath .githooks

visual:         ## Screenshot the dashboard (server + `obscura serve` running)
	mkdir -p .visual
	cd tools/visual && npm ci && OUT=$(CURDIR)/.visual node check.mjs
