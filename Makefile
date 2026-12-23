GO            ?= go
GOLANGCI_LINT ?= $(shell command -v golangci-lint 2>/dev/null || echo $(HOME)/go/bin/golangci-lint)
BUF           ?= $(shell command -v buf 2>/dev/null || echo $(HOME)/go/bin/buf)
MDBOOK        ?= mdbook
COVER_PROFILE ?= coverage.out
VERSION       ?= dev

.PHONY: generate build test test-op test-integration test-vm cover lint docs docs-gen dev demo stop clean

## generate: regenerate mocks and protobuf code; idempotent
generate:
	$(GO) generate ./...
	$(BUF) lint
	$(BUF) generate

## build: build the front (web/ -> cmd/orc/dist), then the Go binary with
## the front embedded (tag embedfront; without it the binary serves no front)
build:
	cd web && npm ci && npm run build
	$(GO) build -tags embedfront -ldflags "-X main.version=$(VERSION)" -o bin/orc ./cmd/orc

## test: unit tests, no network, no external processes besides the shell
test:
	$(GO) test -race ./...

## test-op: the variant built with -tags op (1Password SDK store): vet everything, test the op package and cmd
test-op:
	$(GO) vet -tags op ./...
	$(GO) test -race -tags op ./internal/integrations/op/... ./cmd/...

## test-integration: tests with the integration build tag (SQLite, DBOS, gRPC, git)
test-integration:
	$(GO) test -race -tags integration ./...

## test-vm: the tests that boot Firecracker VMs, not run by CI (needs /dev/kvm
## and docker); images/firecracker/test-vm.sh -run <test> runs one
test-vm:
	images/firecracker/test-vm.sh

## cover: line coverage per package with thresholds (85% core logic, 70% elsewhere),
## unit and integration tests together
cover:
	$(GO) test -tags integration -coverpkg=./internal/... -coverprofile=$(COVER_PROFILE) ./... > $(COVER_PROFILE).log 2>&1 || { cat $(COVER_PROFILE).log; exit 1; }
	$(GO) run ./tools/covercheck -profile $(COVER_PROFILE)

## lint: golangci-lint (with the import rules of .golangci.yml) and eslint
lint:
	$(GOLANGCI_LINT) run ./...
	$(GOLANGCI_LINT) run --build-tags integration ./...
	cd web && ([ -d node_modules ] || npm ci) && npm run lint

## docs-gen: write the generated docs (docs/reference/, docs/SUMMARY.md) from
## the definitions in Go
docs-gen:
	$(GO) run ./cmd/orc docs generate

## docs: the documentation portal (docs/ -> book/, mdBook; navigation in the
## generated docs/SUMMARY.md); fails first when generated files are stale;
## `mdbook serve` for a live preview
docs:
	$(GO) run ./cmd/orc docs generate --check
	$(MDBOOK) build

## dev: the demo (examples/demo.yaml) in orc dev against fake GitHub and Jira
## (cmd/fakeservices, which also plays the humans) with the fake agent and
## local repositories; UI on http://localhost:8080 (admin / $$ORC_UI_PASSWORD,
## default "dev"). The run starts when fakeservices labels DEMO-1 "agent".
dev: build
	$(GO) build -o bin/fakeagent ./cmd/fakeagent
	$(GO) build -o bin/fakeservices ./cmd/fakeservices
	examples/dev/setup.sh
	./bin/fakeservices --seed examples/.work/seed & pid=$$!; trap 'kill $$pid' EXIT; \
	DEMO_GITHUB_TOKEN=demo-github-token DEMO_GITHUB_SECRET=demo-github-secret \
	DEMO_JIRA_EMAIL=demo@example.com DEMO_JIRA_TOKEN=demo-jira-token DEMO_JIRA_HOOK=demo-jira-hook \
	DEMO_SLACK_TOKEN=demo-slack-token DEMO_SLACK_SECRET=demo-slack-secret \
	ORC_UI_PASSWORD=$${ORC_UI_PASSWORD:-dev} ./bin/orc dev --config examples/dev/orc.yaml --worker examples/dev/worker.yaml

## demo: alias of dev
demo: dev

## stop: stop a running `make dev` / `make demo` (orc dev, fake services, fake agents)
stop:
	-pkill -f 'bin/orc dev --config examples/dev/orc.yaml' || true
	-pkill -f 'bin/fakeservices' || true
	-pkill -f 'bin/fakeagent' || true

## clean: stop, then remove build outputs and the dev/demo state (data, repos, worktrees)
clean: stop
	rm -rf bin book cmd/orc/dist examples/.work data $(COVER_PROFILE)
