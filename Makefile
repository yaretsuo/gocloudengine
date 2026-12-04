APP      := app
BIN_DIR  := bin
GO       ?= go
PYTHON   ?= python3
VERSION  := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -buildid= -X main.Version=$(VERSION)

.PHONY: build run test test-race test-integration test-critical test-browser lint vet fmt check fuzz cover docker-build assets assets-check release migrate-up migrate-down migrate-reset migrate-version
build:
	CGO_ENABLED=0 $(GO) build -mod=readonly -buildvcs=false -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(APP) ./cmd/app
run:
	$(GO) run -mod=readonly ./cmd/app serve
test:
	$(PYTHON) scripts/ci/test.py unit
test-race:
	$(PYTHON) scripts/ci/test.py race
test-integration:
	$(PYTHON) scripts/ci/test.py integration --postgres $(or $(POSTGRES),17)
test-critical:
	$(PYTHON) scripts/ci/test.py critical --postgres $(or $(POSTGRES),17)
test-browser:
	$(PYTHON) test/acceptance/b5_browser.py
	$(PYTHON) test/acceptance/b7_e2e.py
	$(PYTHON) test/acceptance/beta4_browser.py
	$(PYTHON) test/acceptance/beta5_browser.py
	$(PYTHON) test/acceptance/beta5_navigation.py
	$(PYTHON) test/acceptance/beta5_directory.py
	$(PYTHON) test/acceptance/beta7_browser.py
	$(PYTHON) test/acceptance/rc37_browser.py
lint:
	$(PYTHON) scripts/ci/lint.py
vet:
	$(GO) vet -mod=readonly ./...
fmt:
	gofmt -w cmd internal test/integration
check:
	$(PYTHON) scripts/ci/check.py
fuzz:
	$(PYTHON) scripts/ci/fuzz.py
cover:
	$(GO) test -mod=readonly -race -count=1 -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out
docker-build:
	docker build --build-arg VERSION=$(VERSION) --build-arg REVISION=$$(git rev-parse HEAD) -t gocloudengine:$(VERSION) .
assets:
	$(PYTHON) scripts/ci/tools.py tailwindcss
	.tools/tailwindcss -c tailwind.config.js -i assets/tailwind.input.css -o internal/web/static/vendor/tailwind.min.css --minify
assets-check:
	$(PYTHON) scripts/ci/assets.py --rebuild
release:
	$(PYTHON) scripts/ci/release.py --version $(VERSION)
migrate-up migrate-down migrate-reset migrate-version:
	$(GO) run -mod=readonly ./cmd/app migrate $(patsubst migrate-%,%,$@)
