# Three-screen wizard implementation

Approved spec: docs/design/simple-setup.md sections 3.2, 4 and 7 (PR 3).
Execution: inline; implementation and PR publication explicitly requested.

1. Add HTTP regression coverage for Connect → Your rule → Try it, derived names,
   consent variants, defaults and opt-outs; prove the old flow fails it.
2. Add platform-neutral simple-setup hooks for rule choices and test posting.
   Reuse connection validation, channel/reaction validation, and install defaults.
   Public selections join before saving; private channels require an invitation.
3. Render three screens, skip the single available plugin chooser, label every
   page simple/legacy, and remove the optional deletion wizard. Existing configs
   stay on the dashboard. Bound fast polling to five minutes and page heartbeats.
4. Update CLI/agent guidance and browser tests. Cover admin/member/no-token,
   invalid credentials, channel joins, opt-outs, Back and duplicate-save safety.
5. Run gofmt, vet, staticcheck v0.8.2, full race tests, noslack and all chromedp
   tests with screenshots. Review, commit with noreply identity, push, open PR,
   wait for green CI; do not merge.

Review focus: deletion consent cannot be bypassed; arbitrary channel ids and
owners cannot grant authority; fast polling expires when the page closes;
credentials never render; old configurations are never rewritten by navigation.
