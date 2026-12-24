# Local helpers for a checkout of this repository.
#
# These targets mirror the cluster-free static steps in
# .github/workflows/go.yml (gofmt, go vet, go mod verify, and
# `go test -race -count=1 ./...`). They do not start PostgreSQL, apply
# migrations, or create a kind cluster. PostgreSQL integration tests skip
# when DATABASE_URL is unset, so `make test` is not the full Go validation job.
#
# GitHub Actions pins Go 1.27.5 with GOTOOLCHAIN=local. go.mod requires
# Go 1.27.0 or newer. Local targets use the SDK already selected on PATH.
#
# `make doctor` only reports local prerequisites for the documented paths.
# It does not install software, start PostgreSQL, or create a kind cluster.
override export GOTOOLCHAIN := local

.PHONY: help build build-react build-benchmark package lint test demo clean doctor

# Keep build and clean inside the documented repository-local output directory.
override BIN_DIR := bin

# VERSION, COMMIT, and DATE are embedded with -ldflags. VERSION defaults to
# git describe --tags --always --dirty, or dev when git is unavailable.
# DATE is UTC and uses SOURCE_DATE_EPOCH when that is set.
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT := $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
export SOURCE_DATE_EPOCH
LDFLAGS := -X github.com/avaargsh/compute-control-panel/internal/buildinfo.Version=$(VERSION) -X github.com/avaargsh/compute-control-panel/internal/buildinfo.Commit=$(COMMIT)

help:
	@echo "Targets:"
	@echo "  make doctor - check local tool prerequisites (read-only; does not install or start anything)"
	@echo "  make build  - compile ccp-demo, ccp-console, compute-control-panel, migrate, kueue-observe, and ccp-pd-cleanup into $(BIN_DIR)/"
	@echo "               VERSION defaults to git describe --tags --always --dirty, or dev when git is unavailable."
	@echo "               Override with: make build VERSION=<version>"
	@printf '%s\n' "  make build-react - build opt-in embedded React Console binaries in $(BIN_DIR)/react/ (run npm ci in web/ first)" "  make package - build an unsigned native Linux candidate bundle in dist/ (clean source, no bin/)"
	@echo "  make build-benchmark - compile offline report CLI into $(BIN_DIR)/ (not included in candidate package)"
	@echo "  make lint   - gofmt -l ., go vet ./..., and go mod verify (no database, no cluster)"
	@echo "  make test   - go test -race -count=1 ./... (PostgreSQL tests skip without DATABASE_URL)"
	@echo "  make demo   - synthetic Demo Console on 127.0.0.1:8081 (loopback only, not authenticated)"
	@echo "  make clean  - delete $(BIN_DIR)/ only; does not clear the Go build cache"

doctor:
	@bash scripts/doctor.sh

build:
	@set -e; \
	  build_date=$$(sh scripts/build-date.sh); \
	  mkdir -p $(BIN_DIR); \
	  flags='$(LDFLAGS) -X github.com/avaargsh/compute-control-panel/internal/buildinfo.Date='"$$build_date"; \
	  for binary in ccp-demo ccp-console compute-control-panel migrate kueue-observe ccp-pd-cleanup; do \
	    go build -ldflags "$$flags" -o "$(BIN_DIR)/$$binary" "./cmd/$$binary"; \
	  done

# Opt-in source build; keep the ordinary native archive contract unchanged.
build-benchmark:
	@set -e; \
	  build_date=$$(sh scripts/build-date.sh); \
	  mkdir -p $(BIN_DIR); \
	  flags='$(LDFLAGS) -X github.com/avaargsh/compute-control-panel/internal/buildinfo.Date='"$$build_date"; \
	  CGO_ENABLED=0 GOWORK=off go build -mod=readonly -ldflags "$$flags" -o "$(BIN_DIR)/ccp-benchmark" ./cmd/ccp-benchmark

package:
	@bash scripts/package-candidate.sh

lint:
	unformatted=$$(gofmt -l .) || exit $$?; \
	if [ -n "$$unformatted" ]; then \
		printf 'Unformatted Go files:\n%s\n' "$$unformatted"; \
		exit 1; \
	fi
	go vet ./...
	go mod verify

test:
	go test -race -count=1 ./...

demo:
	@echo "Starting synthetic Demo Console. Open http://127.0.0.1:8081 in a browser on this machine."
	@echo "This process is not production, is not authenticated, and rejects non-loopback binds."
	go run ./cmd/ccp-demo -addr 127.0.0.1:8081

clean:
	rm -rf $(BIN_DIR)

# Dependencies must have been installed with npm ci from web/package-lock.json.
# Keep preview binaries distinct from the existing default release candidates.
build-react:
	cd web && CCP_CONSOLE_MODE=demo CCP_API_TARGET=http://127.0.0.1:8081 npm run build
	@set -e; \
	  build_date=$$(sh scripts/build-date.sh); \
	  mkdir -p $(BIN_DIR)/react; \
	  flags='$(LDFLAGS) -X github.com/avaargsh/compute-control-panel/internal/buildinfo.Date='"$$build_date"; \
	  for binary in ccp-demo ccp-console; do \
	    go build -mod=readonly -tags ccp_react -ldflags "$$flags" -o "$(BIN_DIR)/react/$$binary" "./cmd/$$binary"; \
	  done
