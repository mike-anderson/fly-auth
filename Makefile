SHELL := /bin/bash

# air lives in GOPATH/bin, which is not always on PATH. Prefer the absolute
# path when it exists, otherwise fall back to whatever `air` resolves to.
GOPATH_BIN := $(shell go env GOPATH)/bin
AIR := $(shell test -x "$(GOPATH_BIN)/air" && echo "$(GOPATH_BIN)/air" || echo air)

# Tailwind CSS standalone CLI (no Node). Pinned; see README "CSS build".
TAILWIND_VERSION := v4.1.18
TAILWIND := .tools/tailwindcss

# Host asset for the standalone binary: macos/linux x arm64/x64.
# NB: no parentheses in these $(shell ...) bodies — a `)` would close the
# expansion early, so this uses sed rather than a case statement.
TAILWIND_OS := $(shell uname -s | tr 'A-Z' 'a-z' | sed -e 's/^darwin$$/macos/' -e 's/^linux$$/linux/')
TAILWIND_ARCH := $(shell uname -m | sed -e 's/^aarch64$$/arm64/' -e 's/^x86_64$$/x64/' -e 's/^amd64$$/x64/')
TAILWIND_ASSET := tailwindcss-$(TAILWIND_OS)-$(TAILWIND_ARCH)
TAILWIND_URL := https://github.com/tailwindlabs/tailwindcss/releases/download/$(TAILWIND_VERSION)/$(TAILWIND_ASSET)

# Bind the dev servers to loopback. Every rebuild writes a fresh unsigned
# binary, so a 0.0.0.0 listener makes macOS re-ask "accept incoming
# connections?" on each restart; 127.0.0.1 never prompts. Override with
# `make dev BIND_HOST=` to reach the server from another device.
BIND_HOST ?= 127.0.0.1
export BIND_HOST

CSS_IN := internal/web/css/input.css
CSS_OUT := internal/web/static/app.css

.PHONY: dev preview build test check css css-watch tools hooks air-install

## tools: download the pinned Tailwind standalone binary into .tools/.
## The daisyUI plugin bundles are committed, so nothing else to fetch.
tools: $(TAILWIND)

$(TAILWIND):
	@case "$(TAILWIND_OS)-$(TAILWIND_ARCH)" in \
		macos-arm64|macos-x64|linux-arm64|linux-x64) ;; \
		*) echo "unsupported host $$(uname -sm) for the Tailwind standalone CLI"; exit 1;; \
	esac
	@mkdir -p .tools
	@echo "downloading $(TAILWIND_ASSET) $(TAILWIND_VERSION)"
	@curl -sfL -o $(TAILWIND) "$(TAILWIND_URL)" || { echo "download failed: $(TAILWIND_URL)"; exit 1; }
	@chmod +x $(TAILWIND)
	@# Gatekeeper tags downloads on macOS; strip it so the binary can run.
	@if [ "$(TAILWIND_OS)" = "macos" ]; then xattr -d com.apple.quarantine $(TAILWIND) 2>/dev/null || true; fi
	@$(TAILWIND) --help >/dev/null 2>&1 && echo "ok: $$($(TAILWIND) --help 2>&1 | head -1)"

## css: compile Tailwind + daisyUI into the embedded stylesheet.
## The output is committed so `go build` and the Dockerfile work unchanged.
css: $(TAILWIND)
	@$(TAILWIND) -i $(CSS_IN) -o $(CSS_OUT) --minify

## css-watch: recompile the stylesheet on change (standalone; `make dev`
## and `make preview` already rebuild CSS via air).
css-watch: $(TAILWIND)
	$(TAILWIND) -i $(CSS_IN) -o $(CSS_OUT) --minify --watch

## dev: run the real gateway (./cmd/proxy) with auto-rebuild on change.
## Requires .env (see .env.example) — needs DATABASE_URL, SESSION_SECRET, SPRITE_TOKEN.
dev: css
	@test -f .env || { echo "missing .env — copy .env.example and fill it in"; exit 1; }
	set -a; . ./.env; set +a; exec $(AIR) -c .air.toml

## preview: run the DB-free, auth-free UI preview (./cmd/preview) with auto-rebuild.
## No .env, no Postgres, no Neon Auth. Fake seeded data. Defaults to :3001.
preview: css
	exec $(AIR) -c .air.preview.toml

build: css
	go build ./...

test:
	go test ./...

## check: what CI cares about. Recompiles the CSS and fails if the committed
## output is stale, so a forgotten `make css` cannot reach main.
check: css
	@git diff --quiet -- $(CSS_OUT) || { \
		echo "ERROR: $(CSS_OUT) is stale — run 'make css' and commit the result"; exit 1; }
	go build ./... && go vet ./... && go test ./...

## hooks: point git at .githooks, whose pre-commit rebuilds the stylesheet
## and adds it to the commit. One-time, per clone.
hooks:
	@git config core.hooksPath .githooks
	@echo "core.hooksPath -> .githooks"

## air-install: (re)install the air binary into GOPATH/bin.
air-install:
	go install github.com/air-verse/air@latest
