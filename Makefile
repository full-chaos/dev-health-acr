.PHONY: content-check install-pre-push-hook fmt fmt-check test test-split test-race test-race-shared test-race-isolated test-race-split test-shuffle-random test-coverage coverage-cobertura isolated-timeout print-gotest-timeout crosscompile hosted-integration web-assertion-integration clients-real vet contract-write contract-test codegraph-contract shard-plan trial-data-checks canonical-receipts build verify release-local release-verify container-contract container-pins container-test container-reproducible container-oci container-scan fullstack-opencode-e2e fullstack-contract o4-oracle-live o4-oracle-capture o4-oracle-preflight o4-oracle-repin o4-owner-share-live

RELEASE_OUTPUT ?= .tmp/release
RELEASE_VERSION ?=
GOTEST_SHUFFLE_SEED ?= 20260727
# CHAOS-3972 raised this from 300s to 420s because
# internal/contextfabric/devhealthschema's full-repo declaration sweep
# (TestNoSecondPhysicalSourceOutsideTheDeclaration) -- CPU-bound,
# regex-matching every line of every .go file under -race's full
# instrumentation cost -- was living on a hair-trigger against the old
# ceiling and tripped it twice in one night as the module grew. That test's
# cost scales with the whole module's size, not with whatever shard it
# happened to land in, so every package sharing its shard was paying rent
# on its growth out of this same budget.
#
# CHAOS-3974 moved that package out: scripts/ci/test-shard.sh excludes it
# from the race-matrix shards this default governs, and it now runs in its
# own CI job (race-devhealthschema) with its own explicit, larger
# GOTEST_TIMEOUT override. This default is deliberately left at 420s rather
# than reverted to 300s -- there is no live measurement of how close other
# packages now sit to 300s on a shared runner, and tightening it back down
# without that evidence risks trading one flake class for another. What
# CHAOS-3974 actually fixes is that this default no longer HAS to keep
# growing on devhealthschema's account: the next time that walk gets more
# expensive, only race-devhealthschema's own timeout needs to move.
GOTEST_TIMEOUT ?= 420s

# GOTEST_JSON=-json makes test-race emit test2json events. The isolated race
# jobs of the dedicated packages set it (scripts/ci/run-isolated-budget.sh
# with RACE_JSON_OUT) so verify can read which tests passed or skipped under
# -race. Empty by default: every other run keeps the plain output.
GOTEST_JSON ?=
# CI partitions the module across shard runners by passing an explicit
# package list; the default is the whole module so local `make test*`
# invocations are unchanged.
GOTEST_PKGS ?= ./...
# Per-package ceiling of the plain (non-race) `go test`; the value is go's own
# default, named so test-split can pass a larger one for isolated packages.
GOTEST_PLAIN_TIMEOUT ?= 10m
# CHAOS-4567: the default timeout an isolated package (scripts/ci/test-shard.sh
# isolated) runs under when test-race-split/test-race-isolated runs it on its
# own, for any isolated package that does not name its own override below.
# Today that is internal/contextfabric/devhealthschema. Mirrors ci.yml's
# race-devhealthschema job, which has passed GOTEST_TIMEOUT=900s since
# CHAOS-3974; keep the two in step. This is the ONLY budget that has to grow
# when the full-repo walk gets more expensive -- GOTEST_TIMEOUT above must not
# move on its account.
GOTEST_ISOLATED_TIMEOUT ?= 900s
# CHAOS-5572: internal/contextfabric's own isolated budget, deliberately a
# separate knob from GOTEST_ISOLATED_TIMEOUT above -- its growth story is
# unrelated to devhealthschema's (rent paid on the shared bucket's total
# package count growing under -race contention, not on this package's own
# -race cost, which measured flat -- see scripts/ci/test-shard.sh), so a
# future retune of one must not silently move the other. Sized >=3x the
# measured -race wall time on a real GH-hosted runner, not bigboy: a 64-core
# box changes the profile for a suite this t.Parallel()-heavy, so bigboy
# solo timing (274-276s, flat across the two shas that broke Release) is not
# a safe stand-in. The real hosted number comes from ci.yml's own race-matrix
# shard (bounded ~20-package contention, not full isolation): 247.735s at
# e7e48b5c, 229.427s at 8299ec38 -- isolation removes contention, so it will
# not run slower than that. 3 * 247.735s ~= 743s; rounded up to 750s.
GOTEST_CONTEXTFABRIC_TIMEOUT ?= 750s
# CHAOS-6342: internal/contextfabric/devhealthsource's own isolated budget
# (its own ci.yml job, race-devhealthsource). Measured 318.8s wall under
# -race on bigboy (32-core, uncontended); a 4-vCPU hosted runner is slower and
# the failed hosted runs were killed at the 420s shared-shard budget. 600s is
# ~1.9x the bigboy figure: deliberately just above the observed range, NOT a
# blanket raise of any shared budget. The hosted job's own duration must be
# re-measured from its first hosted run (race-devhealthsource prints it and
# fails past 85% of this budget) and this number retuned from that evidence.
GOTEST_DEVHEALTHSOURCE_TIMEOUT ?= 600s
# internal/mcp's own isolated budget (its own ci.yml job, race-mcp). Hosted
# shard time was 225-380s over 38 runs (p99 380s); 380s x 1.2 = 456s, rounded
# to 480s. Retune from the first isolated main runs' race.json.
GOTEST_MCP_TIMEOUT ?= 480s
# internal/contracts/v1's own isolated budget (its own ci.yml job,
# race-contracts-v1). Hosted shard-4 time was 143-367s over 45 runs (p99 367s);
# 367s x 1.2 = 440s. Retune from the first isolated main runs' race.json.
GOTEST_CONTRACTS_V1_TIMEOUT ?= 440s
# CHAOS-12717: internal/api's own isolated budget (its own ci.yml jobs,
# race-api and race-api-heavy, split by scripts/ci/api-heavy-tests.txt). In
# race shard 3 it sat at the 357s guard of the 420s shard budget (357.045s main
# bc763284, 362.3s #1956, 339.1s main db3d95ab, 214s on a PR run). Each half
# keeps the SAME 420s: the split, not a larger number, makes the headroom.
GOTEST_API_TIMEOUT ?= 420s
# internal/contextfabric/factoracle's own isolated budget (its own ci.yml job,
# race-factoracle). The package seeds a ClickHouse store from the venue capture
# and replays 95 cases; it ran 100s in a shared 420s race shard before the
# capture of the venue at ops 5c9a3d32 and was killed at 420s twice after it.
# Hosted wall times of its own job: 353s, then 540s on the next tip (same
# package, runner variance x1.5), so 600s failed its own 85% guard; 900s keeps
# the guard at 765s above the worst seen. NOT a raise of a shared budget; the
# job prints its wall time and fails past 85% of this number.
GOTEST_FACTORACLE_TIMEOUT ?= 900s
# CHAOS-7282: internal/contextfabric/devhealthfacts' plain (non-race) budget,
# used by its own `unit` matrix leg (scripts/ci/test-shard.sh unit-dedicated
# legs; ci.yml). The package is ONE serial test binary: 445 tests, one shared
# ClickHouse container, per-test wall summing to 816s of an 866s package wall
# on main cdc7222a (869s on #735) -- measured while sharing a runner with
# sibling packages, against the old 900s ceiling (34s of margin). 1800s is
# >= 2x that worst measured wall; it is a ceiling for a hung binary, not a
# target. The hosted dedicated leg prints its own duration and the budget
# must be retuned from that evidence (see the CHAOS-7282 PR).
GOTEST_DEVHEALTHFACTS_TIMEOUT ?= 1800s
VERSION_PKG := github.com/full-chaos/dev-health-acr/internal/version

# Pinned exact versions (not @latest) so the coverage/JUnit toolchain is
# reproducible across CI and local runs. gotestsum wraps `go test`, so the
# JUnit report and the coverage profile come from a single test run rather
# than running the suite twice; gocover-cobertura then converts the Go
# coverage profile into the Cobertura XML the TestOps ingester's coverage
# sniffer accepts.
# CHAOS-6777: every go test target runs its binaries through this wrapper so
# each package binary gets its own testcontainers session and reaper.
GOTEST_EXEC := -exec $(CURDIR)/scripts/ci/testcontainers-session-exec.sh

# CHAOS-10226: the production-size proofs (build tag sizeproof) run in the
# plain unit run only; the -race targets never pass it. Guarded by
# internal/contextfabric/falkorgraph/sizeproof_guard_test.go. That guard sees only
# tests it can name; scripts/ci/shard-budget-guard.sh is the measured second net:
# a race job fails a top-level test over 300 s (scripts/ci/race-slow-tests.tsv lifts one).
GOTEST_PLAIN_TAGS := -tags sizeproof

GOTESTSUM_VERSION := v1.13.0
GOCOVER_COBERTURA_VERSION := v1.5.0
COVERAGE_DIR ?= .tmp/coverage
COVERAGE_PROFILE := $(COVERAGE_DIR)/cover.out
COVERAGE_COBERTURA := $(COVERAGE_DIR)/coverage.xml
COVERAGE_JUNIT := $(COVERAGE_DIR)/junit.xml
COVERAGE_JSON := $(COVERAGE_DIR)/go-test.json
LOCAL_BUILD_VERSION := $(shell awk -F'"' '/^const localBuildVersion = / { print $$2; exit }' internal/version/version.go)
LOCAL_BUILD_COMMIT := $(shell git rev-parse HEAD)
LOCAL_BUILD_DATE := $(shell TZ=UTC0 git show -s --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ HEAD)
LOCAL_BUILD_LDFLAGS := -buildid= -X $(VERSION_PKG).Version=$(LOCAL_BUILD_VERSION) -X $(VERSION_PKG).Commit=$(LOCAL_BUILD_COMMIT) -X $(VERSION_PKG).Date=$(LOCAL_BUILD_DATE)

# Full-stack Context Fabric acceptance (CHAOS-3065). See docs/fullstack-acceptance.md.
# The product repo is the parent of this checkout for a plain clone, but a git worktree lives
# at <root>/acr/worktrees/<name>, where the parent is the worktrees directory. Pick the
# nearest ancestor that actually holds the product compose file, so the documented one-command
# entry point works from either layout; an explicit DEV_HEALTH_ROOT always wins.
DEV_HEALTH_ROOT ?= $(firstword $(foreach d,$(abspath ..) $(abspath ../..) $(abspath ../../..) $(abspath ../../../..),$(if $(wildcard $(d)/compose.yml),$(d))))
E2E_COMPOSE ?= $(DEV_HEALTH_ROOT)/compose.yml
E2E_WEB_ROOT ?= $(DEV_HEALTH_ROOT)/web
E2E_SCENARIO ?= smoke
E2E_MODEL ?= scripted
E2E_WEB ?= auto
E2E_PROJECT ?= acr-fs-$(shell date -u +%Y%m%d)-$(shell echo $$$$)

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './vendor/*')

content-check:
	scripts/ci/content-sanity.sh

install-pre-push-hook:
	hook="$$(git rev-parse --git-path hooks)/pre-push"; \
	if [ -e "$$hook" ]; then echo "$$hook already exists; not overwriting it"; exit 1; fi; \
	mkdir -p "$$(dirname "$$hook")" && cp scripts/ci/pre-push-content-sanity.sh "$$hook" && chmod +x "$$hook" && echo "installed $$hook"

fmt-check:
	@files="$$(gofmt -l $$(find . -name '*.go' -not -path './vendor/*'))"; \
	if [ -n "$$files" ]; then echo "Go files need formatting:"; echo "$$files"; exit 1; fi

test:
	go test $(GOTEST_EXEC) $(GOTEST_PLAIN_TAGS) -count=1 -timeout $(GOTEST_PLAIN_TIMEOUT) $(GOTEST_PKGS)

# The plain suite over the same partition the race suite and CI use: the
# shared packages in one invocation at the default ceiling, then each isolated
# package (scripts/ci/test-shard.sh isolated) as its own invocation under its
# own ceiling. Package parallelism inside one unsharded `go test ./...` makes
# the heavy packages contend for CPU; a solo isolated run does not, and the
# ceiling it needs is measured against solo runs (GOTEST_ISOLATED_TIMEOUT).
test-split:
	$(MAKE) test GOTEST_PKGS="$$(scripts/ci/test-shard.sh 1 1)"
	@for pkg in $$(scripts/ci/test-shard.sh isolated); do \
		case "$$pkg" in \
			*/internal/contextfabric) timeout="$(GOTEST_CONTEXTFABRIC_TIMEOUT)" ;; \
			*/internal/contextfabric/devhealthsource) timeout="$(GOTEST_DEVHEALTHSOURCE_TIMEOUT)" ;; \
			*/internal/contextfabric/factoracle) timeout="$(GOTEST_FACTORACLE_TIMEOUT)" ;; \
			*/internal/mcp) timeout="$(GOTEST_MCP_TIMEOUT)" ;; \
			*/internal/contracts/v1) timeout="$(GOTEST_CONTRACTS_V1_TIMEOUT)" ;; \
			*/internal/api) timeout="$(GOTEST_API_TIMEOUT)" ;; \
			*/internal/contextfabric/devhealthfacts) timeout="$(GOTEST_DEVHEALTHFACTS_TIMEOUT)" ;; \
			*) timeout="$(GOTEST_ISOLATED_TIMEOUT)" ;; \
		esac; \
		echo "test-split: $$pkg (GOTEST_PLAIN_TIMEOUT=$$timeout)"; \
		$(MAKE) test GOTEST_PKGS="$$pkg" GOTEST_PLAIN_TIMEOUT="$$timeout" || exit $$?; \
	done

# test-race runs the same suite with the race detector and randomized test
# order. -count=1 defeats the build cache so a warm-cache result cannot stand
# in for a fresh run, and the pinned shuffle seed catches order-coupled state
# that only passes because an earlier test happened to leave a seam in the
# right position) that a fixed run order can hide indefinitely. This no
# longer contrasts with a separate plain CI run: in CI, the cold non-race run
# is now the coverage-instrumented `test-coverage` run below, while `make
# test` stays the plain, dependency-free local gate.
test-race:
	go test $(GOTEST_EXEC) -count=1 -race $(GOTEST_JSON) -shuffle=$(GOTEST_SHUFFLE_SEED) -timeout $(GOTEST_TIMEOUT) $(GOTEST_PKGS)

# CHAOS-4567: the split ci.yml already runs (CHAOS-3974) -- the shared
# packages under GOTEST_TIMEOUT, the isolated packages under their own,
# larger budget -- as ONE target, so `make verify` locally and the Release
# workflow's `make verify` exercise the same partition CI does. Before this,
# release.yml ran `test-race` unsharded over ./... at 420s and
# devhealthschema's full-repo walk timed it out on every main merge from
# a4e2e5a3 (#327) on, which stopped image publication (GHCR :latest stuck
# at 87bf4d06) while PR CI stayed green on its isolated shard.
# scripts/ci/test-shard.sh is the single source for both sets: `1 1` is
# every non-isolated package (one shard of one), `isolated` is the rest, so
# scripts/ci/test-shard-closure.sh's proof that the two cover `go list
# ./...` exactly once applies here unchanged.
test-race-shared:
	$(MAKE) test-race GOTEST_PKGS="$$(scripts/ci/test-shard.sh 1 1)"

# CHAOS-5572: each isolated package runs as its OWN `go test` invocation,
# sequentially, rather than one `go test pkg1 pkg2 ...` call. `go test` runs
# multiple packages named on one command line concurrently by default --
# the same mechanism that makes test-race-shared's single combined
# invocation contend (see scripts/ci/test-shard.sh) -- so a flat
# multi-package call here would just move that same contention bug down to
# a smaller scale between the isolated packages themselves instead of
# removing it. Sequential, one package's resources at a time, is what
# "isolated scope" is supposed to mean. The per-package timeout lookup
# below is what makes GOTEST_CONTEXTFABRIC_TIMEOUT (and any future
# isolated package's own override) actually apply to only that package,
# instead of every isolated package sharing whatever GOTEST_ISOLATED_TIMEOUT
# happens to be set to. internal/releasebuild pins this selection.
test-race-isolated:
	@for pkg in $$(scripts/ci/test-shard.sh isolated); do \
		case "$$pkg" in \
			*/internal/contextfabric) timeout="$(GOTEST_CONTEXTFABRIC_TIMEOUT)" ;; \
			*/internal/contextfabric/devhealthsource) timeout="$(GOTEST_DEVHEALTHSOURCE_TIMEOUT)" ;; \
			*/internal/contextfabric/factoracle) timeout="$(GOTEST_FACTORACLE_TIMEOUT)" ;; \
			*/internal/mcp) timeout="$(GOTEST_MCP_TIMEOUT)" ;; \
			*/internal/contracts/v1) timeout="$(GOTEST_CONTRACTS_V1_TIMEOUT)" ;; \
			*/internal/api) timeout="$(GOTEST_API_TIMEOUT)" ;; \
			*) timeout="$(GOTEST_ISOLATED_TIMEOUT)" ;; \
		esac; \
		echo "test-race-isolated: $$pkg (GOTEST_TIMEOUT=$$timeout)"; \
		$(MAKE) test-race GOTEST_PKGS="$$pkg" GOTEST_TIMEOUT="$$timeout" || exit $$?; \
	done

test-race-split: test-race-shared test-race-isolated

# Keep randomized order discovery out of the deterministic verification gate.
test-shuffle-random:
	go test $(GOTEST_EXEC) -count=1 -race -shuffle=on -timeout $(GOTEST_TIMEOUT) $(GOTEST_PKGS)

# The tool fetch is the only step retried (scripts/ci/retry.sh): a module proxy
# reset is transient. The test run itself is never retried or rerun: a
# deterministic failure would re-run the whole package suite per attempt, and
# gotestsum --rerun-fails would overwrite -coverprofile with the rerun's.
# scripts/ci/test-coverage-no-suite-retry.sh pins this.
# test-coverage produces machine-readable CI artifacts: JUnit XML for test
# results, Cobertura XML for coverage, and a gotestsum JSON stream for
# failure analysis. gotestsum wraps a single `go test` invocation (forwarding
# everything after `--`), so the JSON stream, the JUnit report, and the
# coverage profile all come from this one run of the suite, not three. CI's
# failure-analysis step reads $(COVERAGE_JSON) directly. This is additive to
# `test`/`test-race`, not a replacement -- those stay the plain,
# dependency-free gate; this target adds reporting on top for CI to publish.
#
# CI uploads both reports with `if: always()` specifically so a failing run
# still leaves a JUnit file showing what failed and a coverage file for the
# lines that did execute. That only works if this target itself keeps going
# past a failing `go test`: the Cobertura conversion below runs whenever a
# coverage profile exists, and the target still exits with the original test
# status afterward, rather than aborting (make's default) at the first
# non-zero command and leaving coverage.xml missing on the one path where
# CI's `if: always()` upload was meant to catch it.
test-coverage:
	mkdir -p $(COVERAGE_DIR)
	scripts/ci/retry.sh go run gotest.tools/gotestsum@$(GOTESTSUM_VERSION) --version
	status=0; \
	go run gotest.tools/gotestsum@$(GOTESTSUM_VERSION) --junitfile $(COVERAGE_JUNIT) --jsonfile $(COVERAGE_JSON) -- \
		$(GOTEST_EXEC) $(GOTEST_PLAIN_TAGS) -count=1 -timeout $(GOTEST_PLAIN_TIMEOUT) -coverprofile=$(COVERAGE_PROFILE) $(GOTEST_PKGS) || status=$$?; \
	if [ -f $(COVERAGE_PROFILE) ]; then \
		scripts/ci/retry.sh go run github.com/boumenot/gocover-cobertura@$(GOCOVER_COBERTURA_VERSION) < $(COVERAGE_PROFILE) > $(COVERAGE_COBERTURA) || status=$$?; \
	fi; \
	exit $$status

# CHAOS-3895: convert the coverage profile at $(COVERAGE_PROFILE) to Cobertura
# XML. In CI's `reports` job that profile is the MERGE of every unit shard's
# (ci/mergetestreports), so Cobertura is produced once, from one profile;
# the gocover-cobertura version is the same pin test-coverage uses. The
# converter runs under `sh -c` so each retry reopens its input and output
# instead of resuming a stdin the failed attempt already consumed.
coverage-cobertura:
	scripts/ci/retry.sh sh -c 'go run github.com/boumenot/gocover-cobertura@$(GOCOVER_COBERTURA_VERSION) < "$$1" > "$$2"' cobertura $(COVERAGE_PROFILE) $(COVERAGE_COBERTURA)

# CHAOS-6220: single source of truth for "what plain (non -race) -timeout
# budget does an ISOLATED package (scripts/ci/test-shard.sh isolated) need,"
# so test-split's own per-package loop above and the CI `unit` job's
# --with-isolated coverage shards (ci.yml, which cannot read a Make variable
# directly) can never silently settle on different budgets for the same
# package. PKG must be the full import path, the same value test-shard.sh
# itself emits. Mirrors the identical case-statement lookup test-split
# (above) and test-race-isolated (below) already use inline for their own
# per-package loops.
isolated-timeout:
	@case "$(PKG)" in \
		*/internal/contextfabric) echo "$(GOTEST_CONTEXTFABRIC_TIMEOUT)" ;; \
		*/internal/contextfabric/devhealthsource) echo "$(GOTEST_DEVHEALTHSOURCE_TIMEOUT)" ;; \
		*/internal/contextfabric/factoracle) echo "$(GOTEST_FACTORACLE_TIMEOUT)" ;; \
		*/internal/mcp) echo "$(GOTEST_MCP_TIMEOUT)" ;; \
		*/internal/contracts/v1) echo "$(GOTEST_CONTRACTS_V1_TIMEOUT)" ;; \
		*/internal/api) echo "$(GOTEST_API_TIMEOUT)" ;; \
		*/internal/contextfabric/devhealthfacts) echo "$(GOTEST_DEVHEALTHFACTS_TIMEOUT)" ;; \
		*) echo "$(GOTEST_ISOLATED_TIMEOUT)" ;; \
	esac

print-gotest-timeout:
	@echo $(GOTEST_TIMEOUT)

crosscompile:
	GOOS=windows GOARCH=amd64 go build ./...
	GOOS=windows GOARCH=amd64 go vet ./...
	GOOS=darwin GOARCH=arm64 go vet ./...
	GOOS=linux GOARCH=amd64 go vet ./...

hosted-integration:
	ACR_CONTAINER_TESTS=1 ACR_HOSTED_INTEGRATION=1 go test ./cmd/acr-api -run '^TestHostedRuntime_real_binary_serves_and_fails_readiness_safely$$' -count=1 -v

# The web assertion on the real acr-api binary with disposable dependencies:
# the accept path (happy, retiring-key) and the refusals that need no other
# input (retired-key, removed-key). The other scenarios of
# scripts/e2e/web-assertion.sh stay a manual run: each starts the whole fixture.
web-assertion-integration:
	@for scenario in happy retiring-key retired-key removed-key; do \
		ACR_CONTAINER_TESTS=1 bash scripts/e2e/web-assertion.sh --scenario "$$scenario" || exit 1; \
	done

clients-real:
	bash scripts/clients/test-conformance.sh --clients opencode,claude-code,codex,cursor
	bash scripts/clients/test-real-clients.sh --self-test
	bash scripts/clients/test-real-clients.sh --self-test-release-dir
	bash scripts/clients/test-real-clients.sh --self-test-leaked-home

vet:
	go vet ./...
	go vet -tags o4venue ./internal/contextfabric/factoracle

# The O4 differential oracle on a live venue (never a pull request gate). The
# venue is named by ACR_O4_* variables; see internal/contextfabric/factoracle.
# ACR_O4_LISTENER_DARK and ACR_O4_OPERATION_DARK name the roots the venue does
# not serve on a path; a root that is unavailable and not named fails the run.
# These two verbs start no container: they call the venue.
o4-oracle-live:
	go test -tags o4venue -count=1 -timeout 25m -run '^TestVenueLive$$' -v ./internal/contextfabric/factoracle

o4-oracle-capture:
	go test -tags o4venue -count=1 -timeout 25m -run '^TestVenueCapture$$' -v ./internal/contextfabric/factoracle

# Read-only check that a venue can be captured, from the ACR_O4_* environment
# alone (any host that serves the required services; docs/o4-venue.md).
o4-oracle-preflight:
	go test -tags o4venue -count=1 -timeout 5m -run '^TestVenuePreflight$$' -v ./internal/contextfabric/factoracle

# The owner-share pair (CHAOS-12691) on a live venue (never a pull request
# gate): ops ORG, TEAM and REPO investment through the ops public GraphQL API
# with a user login, against the owner shares of the venue. Needs
# ACR_O4_OPS_API_URL, ACR_O4_OPS_EMAIL, ACR_O4_OPS_PASSWORD_FILE (0600),
# ACR_O4_ORG_ID and one source of the owners: ACR_O4_OWNERSHIP_EXTRACT, the
# venue operator's output of
# internal/contextfabric/factoracle/testdata/owner_share_venue_extract.sql
# (SELECT only, run in the venue ClickHouse pod; a 0600 file the running user
# owns, refused when its snapshot is older than ACR_O4_OWNERSHIP_EXTRACT_MAX_AGE,
# default 15m, at the last ops call), or ACR_O4_CLICKHOUSE_DSN_FILE (and
# optional ACR_O4_CLICKHOUSE_ADDR); never both. Optional ACR_O4_OPS_DIAL_ADDR,
# ACR_O4_WINDOW_END, ACR_O4_REPORT_FILE (the verdict goes to its .owner_share
# sibling). A finding fails the run. It starts no container: it calls the venue.
o4-owner-share-live:
	go test -tags o4venue -count=1 -timeout 15m -run '^TestVenueOwnerShareLive$$' -v ./internal/contextfabric/factoracle

# Pins the outcome of the recorded mode again, with this build's fact
# providers, after a change to them that is meant. Needs Docker, not a venue.
# Review the diff of testdata/venue/manifest.json before the commit.
o4-oracle-repin:
	ACR_O4_REPIN=1 go test $(GOTEST_EXEC) -count=1 -timeout 10m -run '^TestOracleOnTheSeededStore$$/^RecordedVenueRunReproducesTheVenue$$' -v ./internal/contextfabric/factoracle

contract-write:
	go run ./cmd/contractcheck -write
	go run ./cmd/operationpolicy

contract-test:
	go run ./cmd/contractcheck
# CHAOS-7036 S1a: contracts/mcp/operations.v1.json (and its embedded copy
# under internal/contextfabric/directread) must equal a fresh generation from
# the vendored ops catalogue in contracts/mcp/ops-catalogue/.
	go run ./cmd/operationpolicy -check
# The Go-struct-to-schema anchor lives in a Go test rather than in
# contractcheck, because it needs go/types over internal/contracts/v1 and
# contractcheck is a dependency-light offline binary. It runs here too so the
# target humans run covers the whole parity chain, not just the
# artifact-to-artifact half of it -- the half that reported OK while a Go wire
# field had no published property at all.
# CHAOS-4867: TestSchemaAndGoBoundsAgree joined this list because it was
# previously reachable only via the full `internal/contracts/v1` package
# suite -- which is where a schema minimum changed ahead of its Go
# constant and `make contract-test` still passed, because the test that
# would have caught it never ran here.
	go test ./internal/contracts/v1/ -run 'TestEverySchemaDocumentAndDefIsBoundOrExempt|TestPublishedSchemaPropertiesMatchGoWireFields|TestPublishedEnumsMatchGoVocabularies|TestReportOrphanSchemaDefs|TestSchemaAndGoBoundsAgree|TestKnownDisagreementsGoSideStillMatchesRecordedValue' -count=1
# The measured answer fixtures. TestMaximalIsSaturated rebuilds a ~520MB
# document once per probed field and takes ~420s; TestEveryBoundIsBreachable takes ~70s plain and ~260s under -race (CHAOS-6360: both are opt-in via
# ACR_RUN_SATURATION_PROBE so the plain suite and Release's shared `go test`
# bucket do not pay it); this target is the explicit opt-in. -timeout 20m:
# the probe plus TestEveryBoundIsBreachable (~70s) overran the 10m default's
# headroom on hosted runners.
	ACR_RUN_SATURATION_PROBE=1 go test ./internal/contracts/v1/ -run 'TestEveryResultFieldIsInTheBoundTable|TestIrreducibleAndMaximalFixturesAreValid|TestEveryBoundIsBreachable|TestIrreducibleUsesTheByteMinimalEncoding|TestMaximalIsSaturated' -count=1 -timeout 20m

codegraph-contract:
	bash scripts/codegraph/verify-contract.sh --fixtures testdata/codegraph/v1.2.0

# CHAOS-4100: offline checks for the trial launcher's shard layout. Starts
# no container, touches no database, calls no model -- see the script's own
# header for why the layout specifically is worth gating.
# CHAOS-4525 added test-seed-corpus-cases.sh here. It is offline by
# construction -- no container, no database, no model, no cluster (the live
# graph is stubbed through ACR_TRIAL_SEED_FALKOR_BIN) -- and skips itself when
# jq is absent.
#
# test-kiac-dsn-reader.sh is DELIBERATELY NOT in this target, despite covering
# guards CHAOS-4525 added (codex review R2 P1, reproduced): it sources
# scripts/trial/common.sh, which hard-exits at SOURCE time unless a sibling
# dev-health checkout with ops/.env exists. The contracts job and release
# `make verify` run in a standalone checkout that has neither, so putting it
# here turned a required check red -- confirmed by cloning this branch to a
# bare directory and running the target ("kiac-dsn-reader checks FAILED (10)"),
# and by the contracts job itself. Making it self-contained means stubbing
# common.sh's entire root resolution, which is larger than this ticket should
# carry, so the underlying gap (no target or workflow runs that suite) stays
# open and is filed rather than papered over.
shard-plan:
	bash scripts/trial/test-shard-plan.sh
	bash scripts/trial/test-seed-corpus-cases.sh
	$(MAKE) trial-data-checks

trial-data-checks:
	bash deploy/local/test-restore-clickhouse-name.sh
	bash deploy/local/test-restore-view-check.sh
	bash deploy/local/test-kiac-refresh-kubeconfig.sh

canonical-receipts:
	bash scripts/e2e/test-canonical-receipts.sh

fullstack-contract:
	bash scripts/deploy/test-compose-auth-workload.sh
	bash scripts/e2e/test-fullstack-opencode.sh
	bash scripts/e2e/test-opencode-runtime-fixture.sh

fullstack-opencode-e2e:
	bash scripts/e2e/fullstack-opencode.sh \
		--compose "$(E2E_COMPOSE)" \
		--overlay deploy/compose/acr.compose.yml \
		--web-root "$(E2E_WEB_ROOT)" \
		--project "$(E2E_PROJECT)" \
		--scenario "$(E2E_SCENARIO)" \
		--model "$(E2E_MODEL)" \
		--web "$(E2E_WEB)"

build:
	go build -trimpath -ldflags "$(LOCAL_BUILD_LDFLAGS)" -o .tmp/acr-api ./cmd/acr-api
	go build -trimpath -ldflags "$(LOCAL_BUILD_LDFLAGS)" -o .tmp/acr-mcp ./cmd/acr-mcp
	go build -trimpath -o .tmp/contractcheck ./cmd/contractcheck
	go build -trimpath -o .tmp/acr-migrate ./cmd/acr-migrate
	go build -trimpath -ldflags "$(LOCAL_BUILD_LDFLAGS)" -o .tmp/acr-projector ./cmd/acr-projector

fixture-graph-e2e:
	bash scripts/e2e/fixture-graph.sh \
		--compose "$(E2E_COMPOSE)" \
		--overlay deploy/compose/acr.compose.yml \
		--project "$(E2E_PROJECT)"

verify: fmt-check vet test-split test-race-split crosscompile contract-test codegraph-contract shard-plan canonical-receipts fullstack-contract build

container-contract:
	bash scripts/container/test-contract.sh

container-pins:
	bash scripts/container/verify-pins.sh

container-test: container-contract
	bash scripts/container/smoke.sh

container-reproducible:
	bash scripts/container/reproducible.sh

container-oci:
	bash scripts/container/oci.sh

container-scan:
	bash scripts/container/scan.sh

release-local:
	@test -n "$(RELEASE_VERSION)" || (echo "RELEASE_VERSION must be a canonical version such as 1.2.3"; exit 1)
	go run ./cmd/releasebuild build --root . --out "$(RELEASE_OUTPUT)" --version "$(RELEASE_VERSION)" --commit "$$(git rev-parse HEAD)" --date "$$(TZ=UTC0 git show -s --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ HEAD)"

release-verify:
	go run ./cmd/releasebuild verify --dir "$(RELEASE_OUTPUT)"
