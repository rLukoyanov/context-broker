# Context Broker (Go) developer commands.
# Usage examples:
#   make run
#   make test
#   make smoke
#   make results        # full test log + coverage + scenario charts

GO ?= go
DATABASE_URL ?= postgres://context_broker:context_broker@localhost:54329/context_broker
CB_ADMIN_TOKEN ?= cb_adm_dev_token_change_me
CB_INGEST_TOKEN ?=
CB_WORKSPACE_ID ?= ws_default
HOST ?= 127.0.0.1
PORT ?= 8787
MCP_HOST ?= 127.0.0.1
MCP_PORT ?= 8788
CB_ADAPTERS_FILE ?=
CB_ADAPTERS_JSON ?=
CB_EXPERIMENT_CONFIG ?=
REPORT_DATABASE_URL ?= postgres://context_broker:context_broker@localhost:54329/context_broker_go_report

export DATABASE_URL CB_ADMIN_TOKEN CB_INGEST_TOKEN CB_WORKSPACE_ID HOST PORT MCP_HOST MCP_PORT CB_ADAPTERS_FILE CB_ADAPTERS_JSON CB_EXPERIMENT_CONFIG

.PHONY: build run mcp mcp-stdio migrate test test-race vet fmt smoke report results clean-results

build:
	$(GO) build ./...

run:
	$(GO) run ./cmd/context-broker

# Standalone MCP server over Streamable HTTP on MCP_HOST:MCP_PORT (/v1/mcp and /mcp).
mcp:
	$(GO) run ./cmd/cb-mcp

# Standalone MCP server over stdio; needs CB_SESSION_TOKEN=cb_sess_...
mcp-stdio:
	@test -n "$(CB_SESSION_TOKEN)" || (echo "CB_SESSION_TOKEN is required (create a session first)" && exit 1)
	CB_SESSION_TOKEN=$(CB_SESSION_TOKEN) $(GO) run ./cmd/cb-mcp -transport stdio

migrate:
	$(GO) run ./cmd/cb-migrate

test:
	$(GO) test -race -count=1 ./...

test-race:
	$(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

smoke:
	$(GO) run ./cmd/cb-smoke

# Writes test logs, coverage, a seeded scenario and SVG charts into ../results.
results:
	mkdir -p ../results/charts
	set -o pipefail; $(GO) test -race -count=1 -v ./... 2>&1 | tee ../results/test-results.txt
	set -o pipefail; $(GO) test -count=1 -coverpkg=./... -coverprofile=../results/coverage.out -covermode=atomic ./... 2>&1 | tee ../results/coverage-summary.txt
	$(GO) tool cover -html=../results/coverage.out -o ../results/coverage.html
	DATABASE_URL=$(REPORT_DATABASE_URL) $(GO) run ./cmd/cb-report -out ../results
	sh ./scripts/render-charts.sh ../results/charts
	python3 ./scripts/make-summary.py ../results

report:
	DATABASE_URL=$(REPORT_DATABASE_URL) $(GO) run ./cmd/cb-report -out ../results

clean-results:
	rm -rf ../results
