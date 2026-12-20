GO ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
DIST ?= dist
SIGNING_KEY ?=
SIGN_FLAG := $(if $(SIGNING_KEY),-signing-key "$(SIGNING_KEY)",)
SEQUENCE ?=
SEQ_FLAG := $(if $(SEQUENCE),-sequence $(SEQUENCE),)
WINDOWS_SIGN_CMD ?=
LDFLAGS := -s -w -X main.version=$(VERSION)
XTERM_VERSION ?= 6.0.0
FIT_VERSION ?= 0.11.0
GO_WINRES_VERSION ?= v0.3.1
WIN_FILE_VERSION := $(shell printf '%s' "$(VERSION)" | sed 's/^v//; s/-.*//' | awk -F. '{printf "%d.%d.%d.%d", $$1+0, $$2+0, $$3+0, $$4+0}')
GOLANGCI_LINT_VERSION ?= v2.14.0
GOVULNCHECK_VERSION ?= v1.11.0
GOLANGCI_LINT := $(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
GOVULNCHECK := $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
SHA256 := $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo "shasum -a 256")

.PHONY: fmt fix vet test lint vuln check build armv7 hooks visual vendor-web release

fmt:            ## Format all Go code
	gofmt -w .

fix:            ## Apply Go modernization fixes
	$(GO) fix ./...

vet:            ## Static analysis
	$(GO) vet ./...

test:           ## Run the test suite
	$(GO) test ./...

lint:           ## Run golangci-lint (standard linters + modernize)
	$(GOLANGCI_LINT) run ./...

vuln:           ## Scan dependencies for known vulnerabilities
	$(GOVULNCHECK) ./...

check: fmt fix vet test lint vuln ## Full local gate (pre-commit hook runs fmt/fix/vet/test)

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

vendor-web:     ## Refresh vendored xterm.js assets
	mkdir -p web/static/vendor
	curl -fsSL -o web/static/vendor/xterm.js https://cdn.jsdelivr.net/npm/@xterm/xterm@$(XTERM_VERSION)/lib/xterm.js
	curl -fsSL -o web/static/vendor/xterm.css https://cdn.jsdelivr.net/npm/@xterm/xterm@$(XTERM_VERSION)/css/xterm.css
	curl -fsSL -o web/static/vendor/addon-fit.js https://cdn.jsdelivr.net/npm/@xterm/addon-fit@$(FIT_VERSION)/lib/addon-fit.js
	curl -fsSL -o web/static/vendor/xterm-LICENSE https://cdn.jsdelivr.net/npm/@xterm/xterm@$(XTERM_VERSION)/LICENSE
	curl -fsSL -o web/static/vendor/addon-fit-LICENSE https://cdn.jsdelivr.net/npm/@xterm/addon-fit@$(FIT_VERSION)/LICENSE

release:        ## Cross-build release binaries + SHA256SUMS into dist/
	rm -rf $(DIST)
	mkdir -p $(DIST)
	GOOS=linux GOARCH=arm GOARM=7 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/roost_linux_armv7 ./cmd/server
	GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/roost_linux_amd64 ./cmd/server
	GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/roost-agent_linux_amd64 ./cmd/agent
	GOOS=linux GOARCH=arm GOARM=7 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/roost-agent_linux_armv7 ./cmd/agent
	GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/roost-agent_darwin_arm64 ./cmd/agent
	GOOS=darwin GOARCH=amd64 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/roost-agent_darwin_amd64 ./cmd/agent
	@set -e; \
	trap 'rm -f cmd/agent/rsrc_windows_amd64.syso cmd/agent-idle/rsrc_windows_amd64.syso' EXIT; \
	$(GO) run github.com/tc-hib/go-winres@$(GO_WINRES_VERSION) make --in deploy/windows/agent-versioninfo.json --out cmd/agent/rsrc --arch amd64 --product-version "$(VERSION)" --file-version "$(WIN_FILE_VERSION)"; \
	$(GO) run github.com/tc-hib/go-winres@$(GO_WINRES_VERSION) make --in deploy/windows/helper-versioninfo.json --out cmd/agent-idle/rsrc --arch amd64 --product-version "$(VERSION)" --file-version "$(WIN_FILE_VERSION)"; \
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST)/roost-agent_windows_amd64.exe ./cmd/agent; \
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags="-s -w -H=windowsgui" -o $(DIST)/roost-agent-idle_windows_amd64.exe ./cmd/agent-idle
	@if [ -n "$(WINDOWS_SIGN_CMD)" ]; then $(WINDOWS_SIGN_CMD) "$(DIST)/roost-agent_windows_amd64.exe"; fi
	cp deploy/install-agent.sh deploy/install-agent.ps1 $(DIST)/
	$(GO) run ./cmd/agent-manifest -version "$(VERSION)" -dir "$(DIST)" -out "$(DIST)/manifest.json" $(SIGN_FLAG)
	cd $(DIST) && $(SHA256) * > SHA256SUMS
	@echo "release $(VERSION) ready in $(DIST)/"
	@ls -lh $(DIST)
