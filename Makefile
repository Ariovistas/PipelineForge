# PipelineForge developer tasks. Run `make help` for the list.

GO ?= go
BIN := bin/pfctl

.PHONY: help build ui test race lint fuzz bench demo webhooks serve screenshots docker compose clean

help: ## show targets
	@grep -E '^[a-z]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

build: ## build pfctl (web UI embedded)
	$(GO) build -trimpath -o $(BIN) ./cmd/pfctl

ui: ## rebuild the web UI into internal/api/ui
	cd ui && npm ci --no-audit --no-fund && npm run build

test: ## Go and UI tests
	$(GO) test ./...
	cd ui && npm test

race: ## Go tests with the race detector
	$(GO) test -race -count=1 ./...

lint: ## gofmt, go vet, eslint and typecheck
	@test -z "$$(gofmt -l cmd internal)" || (gofmt -l cmd internal && exit 1)
	$(GO) vet ./...
	cd ui && npm run lint && npm run typecheck

fuzz: ## 20s of fuzzing per target
	$(GO) test ./internal/compiler -run '^$$' -fuzz '^FuzzCompile$$' -fuzztime 20s
	$(GO) test ./internal/yamlite -run '^$$' -fuzz '^FuzzParse$$' -fuzztime 20s
	$(GO) test ./internal/junit -run '^$$' -fuzz '^FuzzParse$$' -fuzztime 20s
	$(GO) test ./internal/logs -run '^$$' -fuzz '^FuzzRedactLine$$' -fuzztime 20s

bench: build ## compiler and scheduler benchmarks against the plan's targets
	./$(BIN) --data $$(mktemp -d)/pf bench

demo: build ## run the end-to-end demo on synthetic data (39 checks)
	./$(BIN) --data ./.pipelineforge-demo demo

webhooks: ## replay the example webhook deliveries against a throwaway demo
	scripts/webhook-walkthrough.sh

serve: demo ## open the operator workspace on the demo data
	./$(BIN) --data ./.pipelineforge-demo serve --worker

screenshots: ## regenerate docs/screenshots (needs PyQt6-WebEngine and xvfb-run)
	scripts/screenshots.sh

docker: ## build the container image
	docker build -t pipelineforge:local .

compose: ## run the container with demo data on 127.0.0.1:8059
	docker compose up --build

clean: ## remove local build output and demo data
	rm -rf bin .pipelineforge-demo
