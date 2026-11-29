# Dependabot consolidation implementation plan and compatibility review

**Goal:** Consolidate #10–#18 and #34 while preserving pinned actions and existing behavior.
**Architecture:** Keep the existing Go application and workflows. Adapt browser tests to the upstream typed action API, explicitly select GoReleaser OSS, and use Go 1.27 throughout.
**Tech stack:** Go, GitHub Actions, Docker, GoReleaser v2.14.1.
**Spec:** The requested ten dependency upgrades; no merge or closing source PRs.

## Plan

- [x] Read upstream notes, inspect inputs and reproduce the browser compile failure.
- [x] Upgrade Go modules, migrate chromedp tests, retain action SHA pins with version comments.
- [x] Align go.mod, Docker builder and every setup-go invocation on Go 1.27; retain go.sum cache invalidation.
- [x] Run vet, staticcheck, race, noslack, browser, packaging, Docker and workflow checks; review the diff.
- [ ] Commit per-PR verdicts, push and open one consolidation PR; leave source PRs open.

## Per-PR compatibility decisions

| PR | Verdict | Upstream evidence and repository impact |
|---|---|---|
| #10 | Included | [websocket 1.8.15](https://github.com/coder/websocket/releases/tag/v1.8.15): compression framing and allocation/timeout fixes; no call-site changes. |
| #11 | Included | [YAML comparison](https://github.com/yaml/go-yaml/compare/v3.0.4...v3.0.6): fixes literal merge-key quoting and maintenance/test changes. Node-based configuration editing remains compatible. |
| #12 | Included | [SDK 1.5](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.5.0), [1.6](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.6.0), [1.7](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.7.0), [1.8](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.8.0): transport content-type/localhost validation and changed default origin protection, input validation as tool errors, protocol 2026-07-28 discovery and cancellation/input limits change. NewServer/AddTool signatures and ToolAnnotations used here remain compatible. HTTP already selects Stateless + JSONResponse; legacy initialization remains supported. SDK 1.6 disables default CrossOriginProtection when nil; internal/web/api.go already validates every supplied Origin against the effective proxy scheme and request host before invoking MCP, preserving the application boundary. No removed MCPGODEBUG flags are configured. No roots, sampling or logging APIs are used. |
| #13 | Adapted | [chromedp migration](https://github.com/chromedp/chromedp/blob/v0.24.0/docs/MIGRATION.md), [0.24](https://github.com/chromedp/chromedp/releases/tag/v0.24.0): Action[T], Do, returned values, typed selectors and cdp.Call replace old interfaces. Browser assertions stay intact; test-only capture helpers compose returned values. cdproto upgrades to 0.160.1; old websocket transport dependencies disappear. Runtime-disabled mode is opt-in and remains unused. |
| #14 | Included | [Buildx 4.0](https://github.com/docker/setup-buildx-action/releases/tag/v4.0.0), [4.4.1](https://github.com/docker/setup-buildx-action/releases/tag/v4.4.1): Node 24; deprecated install and config/config-inline inputs removed (use buildkitd-config/buildkitd-config-inline when needed). Our calls use defaults and consume no outputs, so no renamed-input adaptation is needed. |
| #15 | Included | [checkout 5](https://github.com/actions/checkout/releases/tag/v5.0.0), [6](https://github.com/actions/checkout/releases/tag/v6.0.0), [7](https://github.com/actions/checkout/releases/tag/v7.0.0), [7.0.1](https://github.com/actions/checkout/releases/tag/v7.0.1): Node 24, credentials move under RUNNER_TEMP, unsafe fork checkout blocked for privileged triggers. All calls retain persist-credentials:false; no pull_request_target/workflow_run trigger or unsafe override is used. |
| #16 | Adapted | [setup-go 6](https://github.com/actions/setup-go/releases/tag/v6.0.0), [7](https://github.com/actions/setup-go/releases/tag/v7.0.0), [7.1](https://github.com/actions/setup-go/releases/tag/v7.1.0), [cache behavior](https://github.com/actions/setup-go/blob/v7.1.0/README.md): Node 24, revised toolchain handling, default cache hash uses go.mod. Explicit cache-dependency-path:go.sum preserves dependency checksum invalidation; go-version is 1.27.x everywhere. |
| #17 | Adapted | [GoReleaser action 7](https://github.com/goreleaser/goreleaser-action/releases/tag/v7.0.0), [7.3](https://github.com/goreleaser/goreleaser-action/releases/tag/v7.3.0), [inputs](https://github.com/goreleaser/goreleaser-action/blob/v7.3.0/action.yml): Node 24 and binary tool-cache reuse. Explicit distribution:goreleaser selects OSS; version:v2.14.1 remains the binary version, independent of action version. [.goreleaser.yaml version 2 schema](https://goreleaser.com/customization/): existing version:2 and formats/format_overrides already use v2 schema; no schema rewrite needed. |
| #18 | Included | [build-push 7](https://github.com/docker/build-push-action/releases/tag/v7.0.0), [7.4](https://github.com/docker/build-push-action/releases/tag/v7.4.0): Node 24; removed DOCKER_BUILD_NO_SUMMARY / DOCKER_BUILD_EXPORT_RETENTION_DAYS and legacy export-build summary support. Neither variable is used. Existing context/platforms/push/provenance/sbom/build-args/tags inputs and digest output remain supported. |
| #34 | Adapted | [Go 1.27 notes](https://go.dev/doc/go1.27): upgrade module floor to go 1.27.0, Docker to pinned golang:1.27, CI and desktop/release setup-go to 1.27.x. No toolchain directive is present, so none can override the chosen version. Go 1 compatibility applies; verify staticcheck and all tests with the new compiler. |

All upgraded actions use Node 24 and require runner >=2.327.1. These workflows use GitHub-hosted ubuntu-latest/macos-latest runners. Authenticated git inside Docker would require >=2.329.0, but these workflows do not use that checkout feature. Preserve full commit SHA pins as required by docs/design/architecture.md.

## Local validation

Passed with Go 1.27.0: `go vet ./...`, `GOTOOLCHAIN=go1.27.0 go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...`, `go test ./...`, `go test -race -count=1 -p 1 ./...`, `go test -tags noslack ./...`, and live-tag compilation (`go test -tags live ./internal/web -run '^$'`, no live credentials).

Passed: both protocol versions in TestHTTPProtocolCompatibility; all five TestBrowser tests with `TMPDIR=/tmp CHATKEEPER_E2E=1` and race detection; `goreleaser check`; `goreleaser release --snapshot --clean --skip=publish` (v2.14.1, six platform archives and SBOMs); archive checksum verification; `go mod verify`; actionlint 1.7.12; `git diff --check`.

`docker build .` initially encountered the host's missing Buildx plugin. It passes with a temporary Buildx v0.39.1 plugin under /tmp; no host configuration change is required. Initial Chrome execution hit the host's long TMPDIR Unix socket path limit; the passing run uses TMPDIR=/tmp, matching CI. Staticcheck must itself run under Go 1.27 (the host default Go is older); setup-go provides that toolchain on CI.

Independent review found no blockers in the final adaptations, SHA pins, protocol tests or live-tag helper. Hosted action execution and native macOS app packaging remain CI checks.
