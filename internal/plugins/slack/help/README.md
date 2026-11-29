# Slack "?" help images

Images for the help topics in [`../guide.go`](../guide.go). They are embedded
with `go:embed` and served by ChatKeeper itself at `/help/slack/<file>`, so the
popovers never load anything from the network. The generic mechanism is
described in [docs/setup-help.md](../../../../docs/setup-help.md).

## Adding a help topic

1. Add a key constant and a `pluginapi.HelpTopic` in `HelpTopics()` in
   `guide.go`: title, numbered steps (wrap exact Slack labels in `**`), common
   mistakes, `Image` + `Alt`, optional `More` images, and `Illustration: true`
   for drawn mocks.
2. Reference the key where the user needs it: `SetupStep.Help`, a
   `pluginapi.Link{Help: ...}`, `"x-help"` on a schema property, a
   `PermissionGroup.Help` or `CleanupSetup.Help`.
3. Add the image here (PNG, 300-1400 px wide, palette-compressed, < 200 KB;
   all images together < 1.5 MB).
4. Run `CHATKEEPER_UPDATE_DOCS=1 go test ./internal/plugins/slack -run TestSetupHelpDoc`
   to refresh `docs/slack-setup-help.md`, then `go test ./...`. `TestGuide` and
   `TestHelpImages` fail on unknown keys, missing images or alt text, unused
   images and oversized files.

## Screenshot rules (this repository is public)

- Capture the real Slack app-settings pages read-only: never click Generate,
  Install, Reinstall, Save, Delete or change a setting; open only dialogs that
  can be cancelled and cancel them.
- Redact before capturing (edit the page's text in the browser) and check the
  result by eye: workspace and app names become "Your Workspace" and
  "ChatKeeper", ids become `T0000000`/`A0000000`, tokens become `xoxb-…`,
  `xoxp-…`, `xapp-…`, avatars and icons become gray boxes, and no URL with ids
  is visible.
- Crop to the relevant area and highlight the one control to use (a
  `#e01e5a` outline, numbered badges when there are two).

## Illustrations

Screens that cannot be captured read-only or without personal data
(`invite_bot.png`, `find_admin.png` and the `workflow_*.png` Workflow Builder screens) are HTML mocks in `illustrations/`,
rendered with `illustrations/render.sh` and marked `Illustration: true`, so the
popover labels them "Illustration".
