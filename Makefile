# SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
#
# SPDX-License-Identifier: Apache-2.0

.POSIX:
.SUFFIXES:

VERSION =

GOFLAGS =

GCI_VERSION = 0.14.0
GO_LICENSES_VERSION = 2.0.1
GOFUMPT_VERSION = 0.12.0
GOLANGCI_LINT_VERSION = 2.15.0
GOLINES_VERSION = 0.13.0
REUSE_VERSION = 6.3.0
VERSOLVE_VERSION = 0.5.0

VERSOLVE_SHA256_AARCH64 = 37847307f0cf227df7d6d9d1e86b5b6ef6199f8afad8ac348b90de2e836b6bc6
VERSOLVE_SHA256_X86_64 = 91769ab121a2ff77296f7a5945016ebe4ec60deeffe7bcce7b1c294748e15e1b

ALLOWED_LICENSES = Apache-2.0,BSD-2-Clause,BSD-3-Clause,MIT

GO_MODULE = github.com/anttikivi/ratatoskr

GO = go
RM = rm -f

# Default target
all: build

# CODE QUALITY & CHECKS

audit: FORCE test lint

lint: FORCE bin/go-licenses bin/golangci-lint
	"$(GO)" mod verify
	"$(GO)" mod download
	command -v uvx >/dev/null 2>&1 && uvx --from='reuse[charset-normalizer]==$(REUSE_VERSION)' reuse lint
	./bin/go-licenses check --include_tests $(GO_MODULE)/... --allowed_licenses="$(ALLOWED_LICENSES)"
	./bin/golangci-lint config verify
	./bin/golangci-lint run
	"$(GO)" mod tidy -diff

test: FORCE
	"$(GO)" test $(GOFLAGS) ./...

# DEVELOPMENT & BUILDING

tidy: FORCE bin/gci bin/gofumpt bin/golines
	command -v uvx >/dev/null 2>&1 && uvx --from='reuse[charset-normalizer]==$(REUSE_VERSION)' reuse annotate -c "Antti Kivi <antti@anttikivi.com>" -l Apache-2.0 --copyright-prefix spdx-symbol *.go .github/**/*.yml internal/**/*.go .golangci.yml Makefile
	"$(GO)" mod tidy -v
	./bin/gci write .
	./bin/golines -m 120 -t 4 --no-chain-split-dots --no-reformat-tags -w .
	./bin/gofumpt -extra -l -w .

build: FORCE versolve
	@version="$(VERSION)"; \
	if [ -z "$${version}" ]; then \
		versolve=versolve; \
		if [ "$$(uname -s)" = Linux ]; then versolve=./bin/versolve; fi; \
		version="$$("$${versolve}" --tag-prefix v --default-branch master)" || exit 1; \
	fi; \
	\
	revision="$$(git rev-parse HEAD)" || exit 1; \
	ldflags="-X $(GO_MODULE)/internal/version.BuildVersion=$${version} -X $(GO_MODULE)/internal/version.Revision=$${revision}"; \
	\
	"$(GO)" build $(GOFLAGS) -ldflags "$${ldflags}" -o ratatoskr$$(go env GOEXE) .

clean: FORCE
	rm -f ratatoskr$$("$(GO)" env GOEXE)
	rm -rf bin

# TOOL INSTALLS

bin/gci: bin/vendor/gci-$(GCI_VERSION)
	ln -sf vendor/gci-$(GCI_VERSION) $@
bin/vendor/gci-$(GCI_VERSION):
	mkdir -p bin/vendor
	GOBIN="$(PWD)/bin/vendor" "$(GO)" install github.com/daixiang0/gci@v$(GCI_VERSION)
	mv bin/vendor/gci $@

bin/go-licenses: bin/vendor/go-licenses-$(GO_LICENSES_VERSION)
	ln -sf vendor/go-licenses-$(GO_LICENSES_VERSION) $@
bin/vendor/go-licenses-$(GO_LICENSES_VERSION):
	mkdir -p bin/vendor
	GOBIN="$(PWD)/bin/vendor" "$(GO)" install github.com/google/go-licenses/v2@v$(GO_LICENSES_VERSION)
	mv bin/vendor/go-licenses $@

bin/gofumpt: bin/vendor/gofumpt-$(GOFUMPT_VERSION)
	ln -sf vendor/gofumpt-$(GOFUMPT_VERSION) $@
bin/vendor/gofumpt-$(GOFUMPT_VERSION):
	mkdir -p bin/vendor
	GOBIN="$(PWD)/bin/vendor" "$(GO)" install mvdan.cc/gofumpt@v$(GOFUMPT_VERSION)
	mv bin/vendor/gofumpt $@

bin/golangci-lint: bin/vendor/golangci-lint-$(GOLANGCI_LINT_VERSION)
	ln -sf vendor/golangci-lint-$(GOLANGCI_LINT_VERSION) $@
bin/vendor/golangci-lint-$(GOLANGCI_LINT_VERSION):
	mkdir -p bin/vendor
	GOBIN="$(PWD)/bin/vendor" "$(GO)" install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$(GOLANGCI_LINT_VERSION)
	mv bin/vendor/golangci-lint $@

bin/golines: bin/vendor/golines-$(GOLINES_VERSION)
	ln -sf vendor/golines-$(GOLINES_VERSION) $@
bin/vendor/golines-$(GOLINES_VERSION):
	mkdir -p bin/vendor
	GOBIN="$(PWD)/bin/vendor" "$(GO)" install github.com/segmentio/golines@v$(GOLINES_VERSION)
	mv bin/vendor/golines $@

versolve: FORCE
	@if [ -z "$(VERSION)" ] && [ "$$(uname -s)" = Linux ]; then $(MAKE) bin/versolve; fi

bin/versolve: bin/vendor/versolve-$(VERSOLVE_VERSION)
	ln -sf vendor/versolve-$(VERSOLVE_VERSION) $@
bin/vendor/versolve-$(VERSOLVE_VERSION):
	mkdir -p bin/vendor
	@set -e; \
	case "$$(uname -s)-$$(uname -m)" in \
		Linux-aarch64) sha256="$(VERSOLVE_SHA256_AARCH64)" ;; \
		Linux-x86_64) sha256="$(VERSOLVE_SHA256_X86_64)" ;; \
		*) echo "no pre-built Versolve for this system, install it manually" >&2; exit 1 ;; \
	esac; \
	\
	name="versolve-$(VERSOLVE_VERSION)-$$(uname -m)-unknown-linux-musl"; \
	archive="bin/vendor/$${name}.tar.gz"; \
	\
	echo "downloading $${name}"; \
	curl -fsSL -o "$${archive}" "https://github.com/anttikivi/versolve/releases/download/v$(VERSOLVE_VERSION)/$${name}.tar.gz"; \
	echo "$${sha256}  $${archive}" | sha256sum -c -; \
	tar -xzf "$${archive}" -C bin/vendor --strip-components=1 "$${name}/versolve"
	mv bin/vendor/versolve $@

# SPECIAL TARGET

FORCE: ;
