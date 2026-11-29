# Usability acceptance harness implementation plan

**Goal:** Execute sections 6–7 of `docs/design/simple-setup.md` against a fresh real web app, with synthetic CI and opt-in disposable-workspace checks.
**Architecture:** A standalone Go browser driver owns semantic actions and measurements, report generation, a test API, and an independent live observer. Missing forthcoming UI is explicitly NOT YET IMPLEMENTED; observed violations fail. No core behavior changes.
**Tech stack:** Go 1.27, chromedp, existing slacktest, real web.App and storage.Read.

1. Add tests for banned copy, budgets, redaction and independent API evidence; observe failures before implementing helpers.
2. Implement browser actions by accessible label/text, per-step masked screenshots, T1–T9 records and dependency-aware missing-UI reports. Create a fresh home and real web.App; make slacktest constructible outside testing.
3. Implement four-message live scenarios with independent replies/history observation, archive integrity reads, undo/cancel/non-owner/baseline/polling/restart/delete-off/member checks. Never derive success from absent API data or unavailable UI.
4. Document invocation and artifact semantics; add advisory fake CI and strict manual release dispatch.
5. Run gofmt, vet, staticcheck v0.8.2, race suite, fake browser run and independent review. Push with noreply author and open the requested PR; watch CI without merging.

Review focus: missing UI must not hide errors; secrets must never enter artifacts; independent observer must paginate and fail closed; an archive must use the integrity-checking read path; release gates must reject incomplete acceptance.
