PLUGIN_ID := mcp-bridge
VERSION ?= 1.0.1
GOOS := $(shell go env GOOS)
GOARCH := $(shell go env GOARCH)

ifeq ($(GOOS),darwin)
	EXT := dylib
else ifeq ($(GOOS),windows)
	EXT := dll
else
	EXT := so
endif

OUT := dist/$(PLUGIN_ID)-v$(VERSION)-$(GOOS)-$(GOARCH).$(EXT)

.PHONY: test build install-local clean

test:
	go test -v ./...

build:
	mkdir -p dist
	CGO_ENABLED=1 go build -buildmode=c-shared -o $(OUT) .
	@echo "Built $(OUT)"

install-local: build
	mkdir -p $(HOME)/.cli-proxy-api/plugins/$(GOOS)/$(GOARCH)
	rm -f $(HOME)/.cli-proxy-api/plugins/$(GOOS)/$(GOARCH)/$(PLUGIN_ID)-v*.$(EXT)
	cp $(OUT) $(HOME)/.cli-proxy-api/plugins/$(GOOS)/$(GOARCH)/$(PLUGIN_ID)-v$(VERSION).$(EXT)
	@echo "Installed to $(HOME)/.cli-proxy-api/plugins/$(GOOS)/$(GOARCH)/$(PLUGIN_ID)-v$(VERSION).$(EXT)"

clean:
	rm -rf dist *.dylib *.so *.dll *.h
