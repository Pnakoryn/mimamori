MODULE  := github.com/Pnakoryn/mimamori
BIN     := mimamori
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT) \
	-X $(MODULE)/internal/version.Date=$(DATE)

.PHONY: build generate test test-live test-race lint lint-ci lint-docs shellcheck spec cross run dev ui-check dev-reset clean

build: generate
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/mimamori

# The minified stylesheet and scripts of the UI (internal/web/ui/min), from internal/web/ui/static
# with tdewolff/minify (pinned in go.mod; downloaded once into the module cache). The generator runs on this machine, also when GOOS/GOARCH
# name another target (the Dockerfile's cross build).
generate:
	GOOS= GOARCH= go generate ./internal/web

# The second line tests what only the dev build has: the demo data of `make dev` and its wiring.
test:
	go test ./...
	go test -tags dev ./internal/demo/ ./cmd/mimamori/

# Live integration tests against the real services; see CONTRIBUTING.md. Skips what has no secrets.
test-live:
	./scripts/e2e-live.sh

# TESTFLAGS: extra go test flags, e.g. TESTFLAGS=-count=1 to bypass the test result cache.
# GOMEMLIMIT: the race build of internal/web lets its heap grow to a 3.5 GB peak (2 GB with the
# limit, same run time), the whole CI runner has 4 GB next to a second job; out of memory, a test
# binary stalled without a test running until go test killed it.
test-race:
	GOMEMLIMIT=1GiB CGO_ENABLED=1 go test -race -timeout 10m $(TESTFLAGS) ./...
	GOMEMLIMIT=1GiB CGO_ENABLED=1 go test -race $(TESTFLAGS) -tags dev ./internal/demo/ ./cmd/mimamori/

lint:
	golangci-lint run ./...
	ast-grep test
	ast-grep scan
	sh scripts/check-migrations.sh

# zizmor does not look in .github/, so the workflow files are passed explicitly. --offline: no
# GitHub API lookups (runs in sandboxes without network).
lint-ci:
	zizmor --offline --config .github/zizmor.yml .github/workflows/*.yml

# Vale with the project's own style (.vale/); needs `vale` on PATH.
lint-docs:
	vale docs README.md

shellcheck:
	shellcheck -s sh deploy/install.sh
	shellcheck -s sh deploy/mimamori.openrc
	shellcheck -s sh scripts/ui-check.sh scripts/dev-settings.sh
	shellcheck -s bash -x scripts/e2e-live.sh deploy/proxmox/deploy.sh deploy/proxmox/teardown.sh deploy/proxmox/remote-deploy.sh scripts/ci-content-mtimes.sh

# The Quint model of follow/plan/grab/approve (specs/approvals.qnt); needs node/npx and the npm
# registry for the first download. QUINT_VERSION pins the simulator; the typescript backend needs
# no download from GitHub (the default rust backend does).
QUINT_VERSION ?= 0.33.1
spec:
	npx --yes @informalsystems/quint@$(QUINT_VERSION) run --backend=typescript specs/approvals.qnt --invariant=safety --max-steps=30 --max-samples=20000

cross: generate
	@mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '$(LDFLAGS)' -o dist/$(BIN)-linux-amd64 ./cmd/mimamori
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '$(LDFLAGS)' -o dist/$(BIN)-linux-arm64 ./cmd/mimamori

run:
	go run ./cmd/mimamori serve

# A throwaway local instance (loopback, no login, dry run) under .dev/, for UI work and
# screenshots: http://127.0.0.1:8099. The build tag `dev` routes /styleguide (every token and
# component) and, with MIMAMORI_DEV_DEMO set, seeds the demo data (internal/demo) into a database
# without series: a catalogue in every state, generated covers, empty library files. The demo
# instance runs no scheduled job and makes no request to any other host. Its airing times are
# those of the week it was seeded in: `make dev-reset` starts over.
# The settings it needs are stored in its database first (scripts/dev-settings.sh): the config file
# holds only bootstrap keys.
# Depends on generate: the server serves the minified CSS/JS copy in internal/web/ui/min/, so an edited app.css would be stale.
dev: generate
	@mkdir -p .dev
	go build -tags dev -o .dev/mimamori ./cmd/mimamori
	sh scripts/dev-settings.sh "$(CURDIR)/.dev/mimamori" "$(CURDIR)/.dev"
	MIMAMORI_DEV_DEMO=1 MIMAMORI_DATA_DIR="$(CURDIR)/.dev/data" .dev/mimamori serve --config deploy/dev/config.toml

# The browser checks of every page (docs/UI.md, "Checks"): a dev instance on a temporary directory,
# Playwright and axe-core from tools/ui-check (`npm ci` there first). Not in CI: the runner has no browser.
ui-check: generate
	sh scripts/ui-check.sh

# Deletes the data and the library of `make dev` (nothing outside .dev/): the next `make dev`
# seeds the demo again, for the current week.
dev-reset:
	rm -rf .dev/data .dev/library

clean:
	rm -rf $(BIN) $(BIN).exe dist
