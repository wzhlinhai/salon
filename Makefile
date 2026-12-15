SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

IMAGE_REGISTRY ?= ghcr.io/wzhlinhai
IMAGE_TAG ?= $(VERSION)

BUILDINFO_PKG := github.com/wzhlinhai/salon/backend/internal/buildinfo
GO_LDFLAGS := -s -w \
	-X $(BUILDINFO_PKG).Version=$(VERSION) \
	-X $(BUILDINFO_PKG).Commit=$(COMMIT) \
	-X $(BUILDINFO_PKG).BuildTime=$(BUILD_TIME)

EVAL_CONCURRENCY ?= 4

.PHONY: help build build-backend build-admin build-images generate test-fast test-race eval-replay lint check-migrations release-check

help: ## 显示可用构建、测试与发布目标
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: build-backend build-admin ## 编译后端二进制（salon/aieval）与前端静态产物

build-backend: ## 编译带版本元数据的 salon 与 aieval 静态二进制
	mkdir -p backend/bin
	cd backend && CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags "$(GO_LDFLAGS)" -o bin/salon ./cmd/salon
	cd backend && CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags "-s -w" -o bin/aieval ./cmd/aieval

build-admin: ## 构建生产模式管理后台 SPA（显式关闭 e2eHooks）
	cd admin && NUXT_PUBLIC_E2E_HOOKS=0 NUXT_TELEMETRY_DISABLED=1 npm run build

build-images: ## 使用自包含多阶段 Dockerfile 构建全部 5 个生产镜像
	docker build -f backend/Dockerfile --target salon \
		--build-arg VERSION="$(VERSION)" \
		--build-arg COMMIT="$(COMMIT)" \
		--build-arg BUILD_TIME="$(BUILD_TIME)" \
		-t "$(IMAGE_REGISTRY)/salon-backend:$(IMAGE_TAG)" backend
	docker build -f admin/Dockerfile \
		-t "$(IMAGE_REGISTRY)/salon-admin:$(IMAGE_TAG)" admin
	docker build -f backend/cmd/analysisexec/Dockerfile \
		-t "$(IMAGE_REGISTRY)/salon-analysisexec:$(IMAGE_TAG)" backend
	docker build -f backend/cmd/browser/Dockerfile \
		-t "$(IMAGE_REGISTRY)/salon-browser:$(IMAGE_TAG)" backend/cmd/browser
	docker build -f backend/cmd/browserproxy/Dockerfile \
		-t "$(IMAGE_REGISTRY)/salon-browserproxy:$(IMAGE_TAG)" backend

generate: ## 重新生成 sqlc、OpenAPI 文档与前端 TypeScript API 类型
	cd backend && go tool sqlc generate
	cd admin && npm run generate:api

test-fast: ## 快速运行脚本单测、前端单测与后端核心快速包测试
	python3 -m unittest discover -s scripts -p 'test_*.py'
	python3 -m unittest discover -s backend/scripts -p 'test_*.py'
	cd admin && npm run test:unit
	cd backend && go test -count=1 ./internal/ai ./internal/aitrace ./internal/devclock ./internal/logging ./internal/storetime ./cmd/salon

test-race: ## 在高并发核心 AI 与 ops 包上运行竞态检测（与 CI 对齐）
	cd backend && go test -race -count=1 -timeout 15m \
		./internal/ai ./internal/storeai ./internal/ops ./internal/slotfill/... ./internal/aidirect ./internal/ai/eval

eval-replay: ## 运行离线 AI 评测回放（可选传 CASSETTE=路径）
	@if [ -n "$(CASSETTE)" ]; then \
		cd backend && go run ./cmd/aieval run --replay "$(CASSETTE)" --concurrency "$(EVAL_CONCURRENCY)"; \
	else \
		cd backend && go test -count=1 -timeout 15m ./internal/ai/eval; \
	fi

check-migrations: ## 检查数据库迁移是否符合 Expand-Contract 策略并运行策略单测
	python3 -m unittest scripts/test_check_migrations.py
	python3 scripts/check_migrations.py

lint: check-migrations ## 运行全仓静态检查（Go 格式/vet/golangci-lint/sqlc diff + 前端 lint/typecheck）
	@cd backend && test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }
	cd backend && go vet ./...
	cd backend && golangci-lint run
	cd backend && go tool sqlc diff
	cd admin && npm run lint
	cd admin && NUXT_TELEMETRY_DISABLED=1 npm run typecheck

release-check: lint ## 发布前全套校验（生成代码一致性、部署脚本语法与 Compose 配置校验）
	$(MAKE) generate
	git diff --exit-code -- backend/internal/db/dbgen admin/app/utils/api.d.ts
	bash -n deploy/deploy.sh
	docker compose --env-file deploy/.env.example -f deploy/compose.prod.yml config --quiet
	docker compose --env-file deploy/.env.example -f deploy/compose.prod.yml -f deploy/compose.langfuse.yml config --quiet
