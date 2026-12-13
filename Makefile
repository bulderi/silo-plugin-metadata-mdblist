.PHONY: build build-all test lint clean logos logos-check

BINARY=plugin
PLATFORMS ?= $(shell jq -r '.supported_platforms[] | "\(.os)/\(.arch)"' manifest.json)
# This unofficial build takes its version from manifest.json, not from
# upstream's tags, so Silo shows which build is installed.
VERSION ?= $(shell jq -r '.version // empty' manifest.json)
LDFLAGS=-s -w -X main.version=$(VERSION)

build:
	@test -n "$(VERSION)" || { echo "VERSION is empty (is jq installed?)" >&2; exit 1; }
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) .

test:
	go test -race ./...

lint:
	golangci-lint run ./...

clean:
	rm -rf $(BINARY) dist

logos:
	PYTHONDONTWRITEBYTECODE=1 python3 extras/build.py

logos-check:
	PYTHONDONTWRITEBYTECODE=1 python3 extras/build.py --check
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s extras -p 'test_*.py'
	node --check extras/runtime.js
	node --check extras/silo-rating-logos.js
	node --test extras/test_runtime.mjs

build-all:
	@test -n "$(VERSION)" || { echo "VERSION is empty (is jq installed?)" >&2; exit 1; }
	@test -n "$(PLATFORMS)" || { echo "PLATFORMS is empty (is jq installed?)" >&2; exit 1; }
	@mkdir -p dist
	@set -e; for platform in $(PLATFORMS); do \
		GOOS=$${platform%%/*} GOARCH=$${platform##*/} CGO_ENABLED=0 \
		go build -trimpath -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$${platform%%/*}-$${platform##*/} .; \
	done
