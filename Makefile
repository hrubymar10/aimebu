.PHONY: test test-race eval-replay eval vet fmt fmt-check test-full test-full-locked test-full-wiring test-upgrade test-release test-release-scratch upload-sourcemaps test-ui test-web test-eval-task e2e gate dev app-build app-release app-tap test-app-build test-app-tap test-tap-commit test-livedbcopy

# A bare `make` runs the Go tests, as it did before the progress runner.
.DEFAULT_GOAL := test

# Go tests run through scripts/gotestprogress, which turns `go test -json` into progress: each package's start and end with a count, every
# failing test with its output, and, when nothing happens for a while, which tests are running and for how long (see CONTRIBUTING.md,
# "Reading the test output"). It is built into tmp/<gohostos>-<gohostarch>/ and rebuilt when its source changes. Its exit status is go test's.
# PLAIN=1 runs plain go test instead; PROGRESS_FLAGS passes flags to it (for example PROGRESS_FLAGS='-quiet 10s -hang 2m').
# The path is keyed by the host platform (GOHOSTOS/GOHOSTARCH, not GOOS/GOARCH: the helper runs on the machine that built it, and a
# cross-compile GOOS in the environment must not send the tests a binary they cannot exec), so a Mac build and a Linux build of one
# checkout never collide. The `go env` runs when make reads the file, before any target, and must stay silent when go is missing (the
# Makefile tests run make without it), so an answer without both words falls back to "unknown" — such a machine cannot build or run the
# helper anyway.
GOTESTPROGRESS_WORDS := $(shell go env GOHOSTOS GOHOSTARCH 2>/dev/null)
GOTESTPROGRESS_DIR := tmp/$(if $(word 2,$(GOTESTPROGRESS_WORDS)),$(word 1,$(GOTESTPROGRESS_WORDS))-$(word 2,$(GOTESTPROGRESS_WORDS)),unknown)
GOTESTPROGRESS := $(GOTESTPROGRESS_DIR)/gotestprogress
PROGRESS_FLAGS ?=
# Git exports repository-local environment to hooks (GIT_DIR and the rest); every test entry point clears the 13 variables that can point git
# at another repository, while keeping GIT_CONFIG_COUNT and GIT_CONFIG_PARAMETERS so caller git config (the guard hooks, safe.directory) still
# applies. A test that sets GIT_DIR for its own child still can; testenv.Isolate clears all 15 because it drops the guard on purpose.
GIT_REPOSITORY_ENV_UNSET := -u GIT_ALTERNATE_OBJECT_DIRECTORIES -u GIT_CONFIG -u GIT_OBJECT_DIRECTORY -u GIT_DIR -u GIT_WORK_TREE -u GIT_IMPLICIT_WORK_TREE -u GIT_GRAFT_FILE -u GIT_INDEX_FILE -u GIT_NO_REPLACE_OBJECTS -u GIT_REPLACE_REF_BASE -u GIT_PREFIX -u GIT_SHALLOW_FILE -u GIT_COMMON_DIR
# Go's own limit for one package's test binary is 10 minutes, which a slow runner (CI's two CPUs) can pass under -race without any test being
# wrong; the progress runner's HANG? line, not this limit, is what finds a stuck test. GO_TEST_TIMEOUT=10m goes back to Go's default.
GO_TEST_TIMEOUT ?= 25m
# The number of CPUs, for the defaults below. It is worked out with getconf (macOS and Linux), then sysctl, then 1, and never with node: a make
# call evaluates it before anything runs, and test-full has to work on a machine that has no node (the web tests run in Docker). Anything that is
# not a whole number counts as 1. It is worked out once, here, before GO_TEST_SHARDS exists: GNU make expands every exported variable to build the
# environment of a $(shell) call, so an exported default that used a lazily evaluated NCPU would be expanded while NCPU is still being worked out.
ifndef NCPU
NCPU := $(shell n=$$(getconf _NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null); [ "$$n" -ge 1 ] 2>/dev/null || n=1; echo $$n)
endif
# The big packages are split over several go test processes that run side by side, so one package is no longer the whole run's length: the
# tests of a package otherwise run mostly one after the other. GO_TEST_SHARDS=package=count,... picks them (see scripts/gotestprogress and
# scripts/shard-weights.json); the default is for a machine with CPUs to spare and is empty below 8 of them, where more processes only compete.
# GO_TEST_SHARDS= (empty) runs every package in one piece, as CI does.
GO_TEST_SHARDS ?= $(shell [ $(NCPU) -ge 8 ] && echo internal/server=4,internal/store=3,cmd/aimebu=2)
export GO_TEST_SHARDS

$(GOTESTPROGRESS): $(wildcard scripts/gotestprogress/*.go) go.mod
	@mkdir -p $(@D)
	GOOS=$(word 1,$(GOTESTPROGRESS_WORDS)) GOARCH=$(word 2,$(GOTESTPROGRESS_WORDS)) go build -o $@ ./scripts/gotestprogress

# gotest runs go test with the given arguments, through the progress runner unless PLAIN=1. The second argument, when set, is environment
# assignments prefixed to the command (a target-specific export is no good here: the macOS make is GNU Make 3.81, which cannot export one).
define gotest
	@if [ -n "$(PLAIN)" ]; then env $(GIT_REPOSITORY_ENV_UNSET) $(2)go test -timeout $(GO_TEST_TIMEOUT) $(1); else env $(GIT_REPOSITORY_ENV_UNSET) $(2)$(GOTESTPROGRESS) $(PROGRESS_FLAGS) -- -timeout $(GO_TEST_TIMEOUT) $(1); fi
endef

test: $(GOTESTPROGRESS) ## Run unit tests
	$(call gotest,./...)

# CI's two CPUs can take over 25m for internal/server under -race.
test-race: GO_TEST_TIMEOUT = 45m
# The handover setting the toolchain-dependent tests of internal/eval/task
# read (internal/eval/task/lane.go): with it, a test whose fixture
# toolchain is not on this host hands itself to the eval lane (a Docker
# run that carries every toolchain) and reports the lane's verdict;
# without it a bare go test fails on such a host, as it always has. It is
# prefixed to this target's go test alone, so no other go test sees it.
test-race: $(GOTESTPROGRESS) ## Run tests with the race detector
	$(call gotest,-race ./...,AIMEBU_EVAL_TASK_LANE_HANDOFF=1 )

# The free layers of the answer-robustness eval (docs/eval.md): recorded streams and canned faults played through the real adapters, the scenario
# validator, the scorer and the report. They need no credential and no network, and are part of `make test` and the gate as well; this runs the
# package alone, quickly, for CI jobs and for working on a fixture. The paid layer is not here.
eval-replay: ## Run the free eval layers (replay corpus, mock harnesses, scenario validator, scorer, report)
	env $(GIT_REPOSITORY_ENV_UNSET) go test -race -count=1 ./internal/eval

# The live eval (docs/eval.md) runs real models through the launchers agents use and spends subscription quota, so it is never part of test-full or the
# gate, and it refuses to run without AIMEBU_EVAL=1. Without --full it is a smoke (two scenarios, one model, one repetition).
EVAL_ARGS ?= --config tmp/eval/config.json
eval: ## Run the live eval (a smoke unless EVAL_ARGS has --full); the caller must export AIMEBU_EVAL=1
	go run ./internal/eval/cmd/evalrun $(EVAL_ARGS)

vet: ## Run go vet
	go vet ./...

fmt: ## Format Go source
	gofmt -w cmd internal scripts

fmt-check: ## Fail if Go source is unformatted
	@test -z "$$(gofmt -l cmd internal scripts)" || { gofmt -l cmd internal scripts; exit 1; }

# The upgrade and browser runs need the whole machine. Every exclusive hold
# sets this marker for its children, including the gate's child lanes.
test-full: ## Run every test in CI, under one exclusive lock
	@if [ "$${AIMEBU_TEST_LOCK_HELD:-}" = exclusive ]; then \
		make test-full-locked; \
	else \
		scripts/test-lock.sh --exclusive make test-full-locked; \
	fi

test-full-locked: fmt-check vet test-race test-web test-eval-task test-full-wiring test-app-build test-app-tap test-tap-commit test-livedbcopy test-upgrade e2e test-release-scratch

test-livedbcopy: ## Check scripts/live-db-copy.sh against a WAL fixture in a temporary root (never the real data root)
	@env $(GIT_REPOSITORY_ENV_UNSET) go run ./scripts/livedbcopy

test-tap-commit: ## Check the signed tap mutation with a local gh stub
	@env $(GIT_REPOSITORY_ENV_UNSET) bash scripts/test-tap-commit.sh

test-app-build: ## Check scripts/app-build.sh against stubbed xcodebuild, ditto and gh, and the app's main-thread source rules (no Xcode needed)
	@env $(GIT_REPOSITORY_ENV_UNSET) bash scripts/test-app-build.sh
	@env $(GIT_REPOSITORY_ENV_UNSET) bash scripts/test-app-source.sh

test-app-tap: ## Check scripts/app-tap.sh against stubbed git, gpg and gh (no network, no real key)
	@env $(GIT_REPOSITORY_ENV_UNSET) bash scripts/test-app-tap.sh

# aimebu-app-mac, ad-hoc signed and not notarized, on a Mac with Xcode (docs/apple.md). VERSION=vX.Y.Z builds that tag from a temporary
# worktree; AIMEBU_APP_SENTRY_DSN=<dsn>|off overrides the Sentry DSN.
app-build: ## Build aimebu-app-mac into dist/apple/aimebu-app-mac-<version>.zip (+ .sha256), ad-hoc signed
	@bash scripts/app-build.sh

app-release: ## app-build of VERSION=vX.Y.Z, then gh release upload of the zip and .sha256 (never --clobber)
	@bash scripts/app-build.sh --release

app-tap: ## Sign, commit and push the tap's aimebu-app cask for VERSION=vX.Y.Z (the zip must already be on the release)
	@bash scripts/app-tap.sh

# The task-eval lane (docs/eval.md, "The toolchain lane"): the five
# toolchain-dependent tests of internal/eval/task run in a pinned image
# that carries go, cargo and node with tsc, so a host that lacks one of
# them (macOS has no node and no cargo) runs them for real instead of
# failing with a Missing. Docker is required, like the web and e2e tests;
# the image is built locally from digest-pinned bases and tagged by its
# Dockerfile's content hash, and the container runs with no network,
# read-only source and the host's module cache mounted read-only.
test-eval-task: ## Run the internal/eval/task tests in the pinned eval-lane image (Docker required)
	@command -v docker >/dev/null 2>&1 || { echo "make test-eval-task: Docker is required: install Docker and start its daemon" >&2; exit 1; }
	@docker info >/dev/null 2>&1 || { echo "make test-eval-task: Docker daemon is not reachable: start Docker" >&2; exit 1; }
	@if [ "$${AIMEBU_TEST_LOCK_HELD:-}" = exclusive ]; then \
		env $(GIT_REPOSITORY_ENV_UNSET) go run ./scripts/eval-lane; \
	else \
		env $(GIT_REPOSITORY_ENV_UNSET) scripts/test-lock.sh --exclusive go run ./scripts/eval-lane; \
	fi

test-full-wiring: ## Check suite wiring and prerequisite failures without servers
	@env $(GIT_REPOSITORY_ENV_UNSET) sh scripts/test-full-wiring.sh

test-upgrade: ## Smoke an upgrade from the previous release tag to HEAD
	@prev=$$(env $(GIT_REPOSITORY_ENV_UNSET) sh scripts/previous-tag.sh HEAD) || exit $$?; \
		echo "Upgrading from $$prev to HEAD"; \
		env $(GIT_REPOSITORY_ENV_UNSET) sh scripts/test-upgrade.sh "$$prev" HEAD

# The release job builds archives in its preceding step. Locally, the test
# builds them too, then checks the archives and starts the standalone server.
test-release: ## Check release archives and the standalone server
	@set -e; unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR; tag=$${RELEASE_TAG:-$$(sh scripts/previous-tag.sh HEAD)}; \
		if [ "$${RELEASE_VERIFY_ONLY:-0}" = 1 ]; then \
			dist="$${AIMEBU_RELEASE_DIST:-dist}"; \
			AIMEBU_RELEASE_DIST="$$dist" go run ./scripts/releasecheck "$$tag" --verify-only; \
			go run ./scripts/standalonecheck "$$dist/aimebu"; \
		else \
			scratch=$$(mktemp -d); trap 'rm -rf "$$scratch"' EXIT; \
			AIMEBU_RELEASE_DIST="$$scratch" go run ./scripts/releasecheck "$$tag"; \
			go run ./scripts/standalonecheck "$$scratch/aimebu"; \
		fi

# Part of a release: sends the web bundle's source maps to Sentry (SENTRY_AUTH_TOKEN, SENTRY_ORG, SENTRY_PROJECT, optionally SENTRY_URL from the
# environment; docs/release.md). `make upload-sourcemaps DRY=1` builds the bundle and lists what would go, without credentials or network.
upload-sourcemaps: ## Upload the web source maps of this checkout to Sentry (a release step)
	@go run ./scripts/uploadsourcemaps $(if $(DRY),--dry-run,)

test-release-scratch: ## Check the default release recipe in a clean checkout
	@env $(GIT_REPOSITORY_ENV_UNSET) scripts/test-release-scratch.sh

WEB_TESTS := entity-refs readonly-key-guard css-layers run-jobs test-lock server-start sentry-off dev-run api-network app-ref chat-model room-panel-model sidebar-model claude-sessions claude-session-import system-events limit-guard sidebar-order preferences presence expiry room-unread room-notify inbox-notifications harness-offer notification-banner update-banner humanize time emoji highlight preview svg-headers macro-import settings-backup composer-markdown composer-paste markdown import-tree import-v1-model quick-commands quick-reactions-model quote-reply message-usage effort-model role-defaults harness-model prompts-model macros-model roles-model general-model notifications-model account-model usage-format usages-model quota-model usage-privacy users-model machines-model project-model shell-model settings-registry room-registry settings-search health-model knowledge-model inbox-model app-badge agents-model agent-log-model agent-summary-model members-model sender-profile-model preact-vendor spawn-model model-order pool-choices harness-version workspace-folder build-version import-problems signin-model setup-model onboarding-model topbar-model telemetry telemetry-consent app-dialog-model context-menu-model popover-owner page-goto emoji-grid-model usage-expiry mount-host download-anchor dom-rule dom-rule-exemptions time-rule boot-root-rule opencode-compact-driver usages-insights-model

# The web tests are plain node scripts, with no npm dependencies. By default they run in Docker, from a digest-pinned image, so that every
# machine runs the same toolchain: the tracked files (listed by `git ls-files` on the host and piped into the container) are copied from the
# read-only /src mount to a tmpfs and run from there, with no network (scripts/test-web-in-container.sh). Copying tracked files only keeps
# untracked local state (a checkout's .aimebu/ worktrees, node_modules, tmp/) out of the 512 MB tmpfs. WEB_TEST_RUNNER=local runs them with
# the node on PATH instead; there is no automatic fallback either way.
# The pin must pass scripts/check-node-ca.cjs (no compromised CA roots (2026-10) in node's bundled or the system store): `make test-web` runs it first.
WEB_TEST_NODE_IMAGE ?= node:24.22.1-alpine3.24@sha256:06d7adf3e0ef61a13f1d28682726366f97a15aa1888c934d3ecec86c33918b53
WEB_TEST_RUNNER ?= docker
# How many of the test-ui scripts run at once. 1 is the slowest and the quietest; the default is a quarter of the CPUs, at most 4.
UI_JOBS ?= $(shell j=$$(( $(NCPU) / 4 )); [ $$j -lt 1 ] && j=1; [ $$j -gt 4 ] && j=4; echo $$j)

test-web: ## Run the browser-free web unit tests (vm over the module source), in Docker (WEB_TEST_RUNNER=local for local node), plus the bundle-ceiling Go test
	@set -e; unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR; \
	scripts/test-lock.sh sh -c 'go test ./internal/server -run TestTheBundleStaysWithinItsCeilings'; \
	case "$(WEB_TEST_RUNNER)" in \
	local) \
		command -v node >/dev/null 2>&1 || { echo "make test-web: WEB_TEST_RUNNER=local, but node is not on PATH: install node, or drop WEB_TEST_RUNNER to run in Docker" >&2; exit 1; }; \
		echo "make test-web: running with local node $$(node --version)"; \
		sh scripts/test-web.sh $(WEB_TESTS) ;; \
	docker) \
		command -v git >/dev/null 2>&1 || { echo "make test-web: git is not on PATH: the Docker run needs it to list the tracked files to copy" >&2; exit 1; }; \
		command -v docker >/dev/null 2>&1 || { echo "make test-web: docker is not on PATH: install Docker, or run with local node: make test-web WEB_TEST_RUNNER=local" >&2; exit 1; }; \
		docker info >/dev/null 2>&1 || { echo "make test-web: the Docker daemon is not reachable: start Docker, or run with local node: make test-web WEB_TEST_RUNNER=local" >&2; exit 1; }; \
		echo "make test-web: running in Docker ($(WEB_TEST_NODE_IMAGE))"; \
		git ls-files -z | docker run --rm -i --network none --read-only --tmpfs /tmp --tmpfs /work:rw,size=512m,mode=1777 --cap-drop ALL --security-opt no-new-privileges \
			-u "$$(id -u):$$(id -g)" -e HOME=/tmp -e TMPDIR=/tmp \
			--mount "type=bind,src=$(CURDIR),dst=/src,readonly" -w /work \
			$(WEB_TEST_NODE_IMAGE) sh /src/scripts/test-web-in-container.sh $(WEB_TESTS) ;; \
	*) echo "make test-web: WEB_TEST_RUNNER must be docker or local, not '$(WEB_TEST_RUNNER)'" >&2; exit 1 ;; \
	esac

# --keep-going: a failing job does not stop the ones that have not started. Every job runs, every failure is listed with its job name at the
# end, and the exit status is still non-zero when anything failed (see CONTRIBUTING.md, "Which test command to run").
# The UI tests start a scratch server and UI_JOBS Chromium instances at once and need the whole machine, so the recipe takes the shared test
# lock's exclusive mode: scripts/test-lock.sh --exclusive waits until every slot is free (AGENTS.md, "Tests and commits"). The one exception is
# the gate: it holds the lock once around both of its lanes. The exclusive holder marks its children
# AIMEBU_TEST_LOCK_HELD=exclusive — a standalone `make test-ui` always locks, and the gate's ui lanes skip the lock they are already inside (a second exclusive
# flock on the same file from inside the hold would wait for the outer one and hang).
test-ui: ## Run Chromium smoke against a scratch server, then the Preact page tests (UI_JOBS=n runs n at once)
	@if [ "$${AIMEBU_TEST_LOCK_HELD:-}" = exclusive ]; then \
		env $(GIT_REPOSITORY_ENV_UNSET) node scripts/run-jobs.cjs -j $(UI_JOBS) --keep-going --label ui --report tmp/ui-report-%p.json scripts/ui-tests.list; \
	else \
		env $(GIT_REPOSITORY_ENV_UNSET) scripts/test-lock.sh --exclusive node scripts/run-jobs.cjs -j $(UI_JOBS) --keep-going --label ui --report tmp/ui-report-%p.json scripts/ui-tests.list; \
	fi

e2e: ## Smoke-test the scratch app in Chromium, Firefox and WebKit inside Docker
	@command -v docker >/dev/null 2>&1 || { echo "make e2e: Docker is required: install Docker and start its daemon" >&2; exit 1; }
	@docker info >/dev/null 2>&1 || { echo "make e2e: Docker daemon is not reachable: start Docker" >&2; exit 1; }
	@if [ "$${AIMEBU_TEST_LOCK_HELD:-}" = exclusive ]; then \
		env $(GIT_REPOSITORY_ENV_UNSET) go run ./scripts/e2e/driver; \
	else \
		env $(GIT_REPOSITORY_ENV_UNSET) scripts/test-lock.sh --exclusive go run ./scripts/e2e/driver; \
	fi

gate: ## The full gate: test-full and test-ui (GATE_UI_RUNS times, default 2) as two lanes side by side
	@env $(GIT_REPOSITORY_ENV_UNSET) sh scripts/gate.sh

AIR_VERSION ?= v1.67.5

dev: ## Run the server with live reload
	go run github.com/air-verse/air@$(AIR_VERSION) -c .air.toml
