# Notes for coding agents

## Setting up ChatKeeper for a user

Follow [docs/agent-setup.md](docs/agent-setup.md). In short:

```sh
chatkeeper setup slack --print-manifest > chatkeeper-manifest.yaml   # create the app from it
# human: Install App > Install to <workspace>; export SLACK_BOT_TOKEN=xoxb-...; export SLACK_USER_TOKEN=xoxp-...
# human, optional: Basic Information > App-Level Tokens, scope connections:write; export SLACK_APP_TOKEN=xapp-...
chatkeeper setup slack --dry-run --channels auto --reactions file_cabinet
# human chooses: delete marked threads from Slack one minute after archiving, or keep them
chatkeeper setup slack --workspace-name team --after-archive delete|keep --channels auto --reactions file_cabinet
```

`--after-archive` is required; never pick it for the human. The browser asks
once on Your rule; its other two screens are Connect and Try it. Defaults
include a thread file and 📥 notification. Public channel selections join the
bot automatically; private channels still need an invitation. The app-level
token is optional and can be added later with Make it instant.

Never print, log or commit tokens; pass them only through environment
variables. Slack has no API for app-level tokens and installing needs the
user's approval, so those stay human clicks. Results are JSON; on failure read
`failed_step`, `messages` and `links`.

## Working on this repository

- Setup help ("?" popovers, permission summary): see
  [docs/setup-help.md](docs/setup-help.md); Slack's topics live in
  `internal/plugins/slack/guide.go` with images in `internal/plugins/slack/help/`.

- Go toolchain from `go.mod`; run `go test ./...` before pushing.
- Platform names (Slack and others) appear only under `internal/plugins/`;
  `internal/architecture` enforces this for code, templates and assets.
- Tests use synthetic fixtures (`TFIXTURE`, `AFIXTURE`, `xoxb-synthetic`);
  never commit real ids or tokens.

The browser setup is Connect → Your rule → Try it. Rules shows the editable sentence. New browser setup enables archive, thread files, 📥 notification and deletion after one minute, with consent. Turn Delete off on Your rule or Rules; turn files and notifications off under Rules > More options. Move archive is in Settings > Advanced; Workflow Builder steps are in Settings > Integrations. Existing YAML schedules remain honoured; Rules can stop a schedule. CLI agents must still ask the human to choose `--after-archive delete|keep`.
