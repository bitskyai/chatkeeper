# Setup help: permission summary and "?" popovers

Plugins explain what they need and how to do each step in the platform's own
UI through the optional `pluginapi.SetupGuide` interface. The host renders it;
all platform-specific text and images stay in the plugin.

```go
type SetupGuide interface {
	Permissions() []PermissionGroup // "What ChatKeeper needs from <platform>"
	HelpTopics() []HelpTopic        // key -> {title, steps, mistakes, image, alt}
	HelpAssets() fs.FS              // embedded images named by HelpTopic.Image/More
}
```

- **Permission summary**: shown open on the first wizard step, collapsed in
  Settings and on the cleanup page. Each `PermissionGroup` is one feature
  (required or optional) with a one-line reason per grant and optional help keys.
- **"?" popovers**: a help key can be attached to a step (`SetupStep.Help`,
  shown as a "Step-by-step help" row), a link (`Link.Help`, a "?" right after
  the button), a form field (`"x-help": "<key>"` in the step's JSON schema) or
  the cleanup credential (`CleanupSetup.Help`, `CleanupSetup.OAuthHelp`).
- **Behaviour**: hover or keyboard focus opens the popover (pure CSS, works
  without JavaScript); `static/help.js` adds tap/click to pin it, Esc and
  outside click to close, `aria-expanded`, and keeps it inside the viewport. The
  button has `aria-controls` pointing at the popover (a `region` labelled by its title). On narrow screens it
  becomes a bottom sheet.
- **Text**: plain text only; `**label**` renders bold for exact button and
  field names. Everything is HTML-escaped.
- **Images**: served same-origin at `/help/<plugin>/<file>` (only files named
  by a topic), so the strict CSP (`default-src 'self'`) holds and nothing is
  fetched from the network.
- **Checks**: `pluginapi.ValidateGuide(plugin, extraKeys...)` verifies unique
  keys, titles, steps, existing images with alt text, and that every referenced
  key exists. Call it from the plugin's tests.

Slack's topics, images and the rules for redacted screenshots are in
[internal/plugins/slack/help/README.md](../internal/plugins/slack/help/README.md);
the generated reference is [slack-setup-help.md](slack-setup-help.md).
