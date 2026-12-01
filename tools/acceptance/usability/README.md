# Usability acceptance harness

Runs the simple-setup acceptance script (design §6) against a fresh app home
in a headless browser and writes `report.md`, `report.json` and screenshots.

```sh
go run ./tools/acceptance/usability -fake                 # synthetic API, about 40 minutes
go run ./tools/acceptance/usability -live -out DIR        # a real workspace, about 25 minutes
```

`NOT YET IMPLEMENTED` is incomplete acceptance, never a pass; `-strict` makes it fail the run.
`DEFERRED` is a task the design postpones under an approved fallback. It is not
a pass, does not fail a strict run, and the summary line and `report.md` show it
with its reason. Only T22 uses it, while the app manifest lacks
`team.billing:read` (live gate G1, design §4.5); once the scope is there, T22
passes or fails.

Each task's result is printed as it ends. `CK_HARNESS_TRACE=FILE` also writes
one line per call the app makes (time, task, whose token, method; never a
token or an argument), which is how a late save or delete is traced.
`CK_HARNESS_APPLOG=FILE` keeps the app's own log, which says why a thread was
kept or a read refused.

## Live mode

Live mode posts, reacts to and deletes test threads, so use a disposable
channel. Every mutation goes through a local proxy that refuses any channel
other than the two named below. Tokens are read from the environment only and
are never printed.

| Variable | What it is |
|---|---|
| `CK_BOT_TOKEN` | Bot token of the app under test (current `setup slack --print-manifest`) |
| `CK_USER_TOKEN` | User token of a workspace admin or owner from the same install. The harness also reacts with it, so add the user scope `reactions:write` to the test app; the product manifest does not ask for it |
| `CK_SECOND_USER_TOKEN` | A second, non-admin identity that can post and react in the channel. T6, T9 and 6.5-member need a real member's user token: the owner list shows people only, so a bot is not offered. With a bot token here they fail and are blocked, not product failures |
| `CK_INDEPENDENT_TOKEN` | A different token that can read the channel's history and reactions; only used to observe |
| `CK_CHANNEL` | Disposable channel; the three identities above and the bot are members |
| `CK_SECOND_CHANNEL` | Another public channel the bot has **not** joined (T5 joins it; remove the bot before a rerun) |
| `CK_APP_TOKEN` | Optional app-level token; enables the instant-mode fixture |

The run deletes every message it posted. A `CLEANUP` row lists anything it could not delete.

## T21 (Workflow Builder), live

T21 needs a paid workspace and `CK_APP_TOKEN`. Only a published Slack workflow
can run a step, so publish one in `CK_CHANNEL` that starts on an emoji
reaction and has one ChatKeeper step, and name its emoji in
`CK_WORKFLOW_REACTION`. Leave the step's Message link empty: the run ends with
the message-link sentence, which the card must repeat, and no confirmation
message is sent outside `CK_CHANNEL`. On a Free workspace T21 reports that the
card says so; it passes on the paid workspace only.

`CK_DOCS_SCREENSHOTS=DIR` with `-fake` also saves the pictures used in README
and `docs/` under stable names. Run it with `TMPDIR=/tmp` so no path of the
machine is in a picture.
