VERSION ?= 0.2.0
BUILD_DIR ?= dist
GOOS ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)
PLUGIN_REPOSITORY ?= $(if $(GITHUB_REPOSITORY),$(GITHUB_REPOSITORY),gnod-x/codex-turn-fold)

EXE_windows = .exe
PLUGIN_EXT_linux = so
PLUGIN_EXT_darwin = dylib
PLUGIN_EXT_windows = dll
PROXY_OUTPUT ?= $(BUILD_DIR)/codex-turn-fold$(EXE_$(GOOS))
PLUGIN_OUTPUT ?= $(BUILD_DIR)/codex-turn-fold.$(or $(PLUGIN_EXT_$(GOOS)),so)

.PHONY: all build plugin test vet fmt check clean

all: build plugin

build:
	mkdir -p "$(BUILD_DIR)"
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -mod=vendor -trimpath -buildvcs=false \
		-ldflags '-s -w -X github.com/gnod-x/codex-turn-fold/internal/buildinfo.Version=$(VERSION)' \
		-o "$(PROXY_OUTPUT)" ./cmd/codex-turn-fold

plugin:
	mkdir -p "$(BUILD_DIR)"
	CGO_ENABLED=1 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -mod=vendor -trimpath -buildvcs=false \
		-buildmode=c-shared \
		-ldflags '-s -w -X main.pluginVersion=$(VERSION) -X main.pluginRepository=$(PLUGIN_REPOSITORY)' \
		-o "$(PLUGIN_OUTPUT)" ./cmd/cliproxy-plugin
	rm -f "$(basename $(PLUGIN_OUTPUT)).h"

test:
	go test -mod=vendor -race -timeout 90s ./...

vet:
	go vet -mod=vendor ./...

fmt:
	gofmt -w cmd internal

check: vet test
	@test -z "$$(gofmt -l cmd internal)"

clean:
	rm -f "$(PROXY_OUTPUT)" "$(PLUGIN_OUTPUT)" "$(basename $(PLUGIN_OUTPUT)).h"
