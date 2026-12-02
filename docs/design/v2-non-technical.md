# ChatKeeper v2: for non-technical users

Design for epic #100 (owner feedback on v0.1.0-rc.11: #80, #82–#99). Read against `main` at 69ba2c8. It builds on [simple-setup.md](simple-setup.md); where the two differ, this file wins.

**The product in one sentence:** react to a thread, ChatKeeper saves it and (if you want) deletes it from Slack. It is the workflow a Free-plan workspace cannot build in Slack.

**Three rules for every screen**

1. **One thing to do.** Each screen has one primary action; everything else is collapsed.
2. **No half-working features.** A control either works end to end in this mode or is not shown.
3. **Always say why.** A feature that is unavailable is shown greyed with one sentence and one fix: *"Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow below does the same job."* Never a silent failure, never a hidden option the user was told about elsewhere.

---

## 1. Research

Slack facts were checked on 2026-11-30 against `docs.slack.dev` and `slack.com/help`, and re-checked the same day for the review of this document. Three labels are used:

- **Certain** = stated on the cited Slack page.
- **Inferred** = our reasoning; Slack does not say it.
- **Live gate (G1–G6)** = must be observed on a real workspace before the named PR merges. Each gate and its fallback is listed in 4.5. Nothing below a live gate is promised to the user until the gate has passed.

### 1.1 Which API tells us the plan and what will work

| Question | Answer | Status |
|---|---|---|
| Plan of the workspace | `team.billing.info` → `{"ok":true,"plan":"free"}`. Values `free`, `std` (Pro), `plus` (Business+), `enterprise`, `compliance`. Scope `team.billing:read`, listed for bot and user tokens, Tier 3. | Method, scope and both token types: certain ([method](https://docs.slack.dev/reference/methods/team.billing.info), [scope](https://docs.slack.dev/reference/scopes/team.billing.read)). That a manifest-created, single-workspace app is granted the scope and gets an answer with its bot token on Free and on paid: **live gate G1** (before PR 0 merges the manifest line) |
| Other methods | `team.info`, `auth.test`, `team.billableInfo`, `apps.connections.open` return **no** plan. `team.accessLogs` answers `paid_only` on Free but needs the broad `admin` user scope. | Certain; we do not use the probe |
| Workflow Builder on Free | "Available on paid plans"; after a downgrade existing workflows stop. | Certain ([help](https://slack.com/help/articles/360035692513-Guide-to-Slack-Workflow-Builder), [Free limits](https://slack.com/help/articles/27204752526611-Feature-limitations-on-the-free-version-of-Slack)) |
| Custom steps on Free | "You cannot develop custom workflow steps using a Free plan." | Certain ([workflow steps](https://docs.slack.dev/workflows/workflow-steps)) |
| How an **existing** app gets a new scope | The app itself must be changed first (App Manifest, or OAuth & Permissions → Scopes), then reinstalled: "Some manifest changes, such as adding scopes, only take effect for existing installs after workspaces reinstall your app." A reinstall alone grants only what the app already asks for. | Certain ([manifests](https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests), [distribution](https://docs.slack.dev/app-management/distribution)) |
| Do tokens change on reinstall? | Saving the manifest "does not modify OAuth tokens that have already been issued". Whether a reinstall hands back the same token strings is **not stated**. | First part certain; the rest unknown. ChatKeeper never promises it: it re-checks the tokens and asks for a re-paste if Slack refuses them. Observed and recorded in G5 |
| Does a Free workspace accept a manifest that contains `functions`? | Not documented. ChatKeeper never offers the steps manifest on Free, so nothing depends on it. | Unknown; noted during G5, changes wording only |
| What must the app contain for steps? | `functions` (one per step), `settings.function_runtime: remote`, `settings.org_deploy_enabled: true`, the `function_executed` bot event, interactivity. The default manifest has none of these (`org_deploy_enabled: false`). | Certain ([manifest reference](https://docs.slack.dev/reference/app-manifest), [workflow steps](https://docs.slack.dev/workflows/workflow-steps)); already encoded in `WorkflowManifest` |
| Is there an API that says "steps are registered and usable"? | None documented. Paid plan + App-Level Token + open connection is **necessary, not sufficient**: the app must also carry the steps and Slack must have registered them. The only proof Slack gives is the `function_executed` event itself ("To receive this event, your app must have a function which is used as a step in a workflow"). | Absence of an API: docs silent. Event as proof: certain ([event](https://docs.slack.dev/reference/events/function_executed)). The whole path (update → reinstall → step appears → event arrives): **live gate G5** |
| Free history limit | Free shows the most recent 90 days; `conversations.history` returns `is_limited` when older messages exist. | Certain (limit, field); inferred that replies behave the same |
| Who can delete other people's messages | Only workspace owners/admins (and owners can restrict further). `users.info` gives `is_admin`/`is_owner`. A bot token deletes only the bot's posts. | Certain ([chat.delete](https://docs.slack.dev/reference/methods/chat.delete)) |
| Bots in the people list | `users.list` objects carry `is_bot`/`is_app_user`. A bot's reaction arrives as `reaction_added` with `user` = the bot's user id. | Fields certain; that the list includes bots is inferred from rc.11 already filtering them out in `person()`; that the event carries the bot's id is inferred, **live gate G4** (PR 3) |
| App id from tokens | `auth.test` → `bot_id` → `bots.info` → `app_id` (already done in `botApp`). | Certain |
| Deep links | `api.slack.com/apps?new_app=1&manifest_yaml=…` is documented. Per-app pages are **not** documented; the repo's live-tested form is `app.slack.com/app-settings/<team id>/<app id>/<page>` (`AppSettingsURL`; the older `api.slack.com/apps/<app id>/<page>` named in #88 no longer resolves). Pages already live-tested: `general`, `socket-mode`. Pages still to validate: `oauth`, `app-manifest`, `install-on-team`. | Create link certain. `general`/`socket-mode` from our own live test. `oauth`, `app-manifest`, `install-on-team`: inferred page names, **live gate G3** (PR 5); until it passes the link opens the generic app list and the words name the page ("App Manifest in the left sidebar") |

**Earliest possible detection.** Before the app is installed ChatKeeper holds no token, so nothing can be asked. The earliest moment is the instant the Bot User OAuth Token lands in the Connect screen. At that moment, in one burst (5 calls): `auth.test`, `bots.info`, `team.info`, `team.billing.info`, and with the user token `users.info` on its owner. The result is a **capability report** stored per workspace and shown on the same screen before the user continues.

**The one scope added:** bot scope `team.billing:read`, in the default manifest, so apps created from now on have it (subject to G1).

**Existing apps: update the app, then reinstall.** Reinstalling alone does not add a scope (table above). ChatKeeper knows which scopes each token really has (the `X-OAuth-Scopes` header `auth.test` returns, already read by `authTest`), so it shows exactly what is missing. Until it is fixed, `missing_scope` means plan *unknown*; nothing is blocked. Home and Settings show one quiet line, "ChatKeeper can't see your Slack plan yet. **Update the app in Slack**", which opens this panel:

```
Update the ChatKeeper app in Slack
1  Add what's missing.                                [Open App Manifest ↗]
   Under  oauth_config → scopes → bot  add this line:
     +      - team.billing:read                                [Copy line]
   Or replace everything with ChatKeeper's manifest:  [Copy full manifest]
   Then click Save Changes in Slack.
2  Reinstall.                                          [Open Install App ↗]
   Install App → Reinstall to Acme → Allow.
[Check again]
If Slack shows different tokens after reinstalling, paste them:  [Replace tokens]
```

- The `+` lines are the **exact difference** between what the app has and what ChatKeeper needs: required scopes minus granted scopes for each token, and, for Workflow Builder (2.6), the step lines. The same panel serves both; it lists only what is missing.
- "Copy full manifest" is offered second, with "If you changed the app yourself, add the lines instead": replacing overwrites the user's own edits.
- **Check again** re-reads `auth.test` and says one of three things: "✓ Slack plan: Free"; "Slack still doesn't list it. Did you click Save Changes before reinstalling?"; or, when Slack refuses a token, the token field turns to "Slack issued a new token. Paste it here." No count of clicks and no promise about tokens appears anywhere in the product.
- Word exception: this panel is the only place outside Activity's technical view that may say "App Manifest" (Slack's own page name) and show a scope as copyable text.

**Capability report** (plugin → host through `pluginapi.Capability{Key, State, Why, FixLabel, FixURL}`; state is `ok`, `limited`, `unavailable`, `unknown`):

| Key | Unavailable / limited when | Sentence shown |
|---|---|---|
| `save` | bot token rejected | "Slack no longer accepts ChatKeeper's token." · Paste a new token |
| `delete_all` | no user token | "ChatKeeper can save threads but can't delete them: the User OAuth Token is missing." · Paste it |
| `delete_all` (limited) | user is not admin/owner | "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages. Threads with other people's messages are saved and stay in Slack." · Ask an admin |
| `instant` | no app-level token, or connection refused | "ChatKeeper checks every 2 minutes. Add the App-Level Token to make it instant." · Add it |
| `builder_steps` | plan is `free` | "Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job." |
| `builder_steps` | paid, no app-level token or no live connection | "Workflow Builder steps need the App-Level Token." · Add it (#80) |
| `builder_steps` (limited) | paid, connected, steps not yet added to the app | "Your Slack app doesn't have ChatKeeper's steps yet." · Update the app |
| `builder_steps` (limited) | steps added, Slack has not run one yet | "Almost ready. Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here." · How to add a step |
| `builder_steps` (unknown) | plan unknown | "ChatKeeper can't see your Slack plan, so it can't tell whether steps will work." · Update the app |
| `old_history` (limited) | plan is `free` or `is_limited` seen | "Slack's Free plan hides messages older than 90 days. ChatKeeper can only save what Slack still shows." |
| `plan` (unknown) | `missing_scope`, or G1 failed | the "Update the app in Slack" line above |

`builder_steps` is `ok` ("Ready") only when **all five** hold: paid plan; App-Level Token; live connection; the user finished the update panel for the steps; and ChatKeeper has received a `function_executed` event for the current set of steps (2.6).

### 1.2 Rate limits and caching

Limits are evaluated per method, per workspace, per app, in one-minute windows; over the limit Slack answers HTTP 429 with `Retry-After` seconds, and other methods keep working ([rate limits](https://docs.slack.dev/apis/web-api/rate-limits), certain). The published tier numbers are **minimum allowances, not caps and not guarantees of smooth service**: Tier 1 "1+ per minute", Tier 2 "20+", Tier 3 "50+", Tier 4 "100+", Special "varies". "Slack does not share precise burst limits externally" and recommends designing for about 1 request per second per method. ChatKeeper therefore budgets against the published minimum and treats a 429 as the real limit whenever one arrives; it never reasons "we are under the number, so we are safe".

The May 29, 2025 change (`conversations.history`/`replies` down to 1 request/min and `limit` at most 15) applies to "applications that are commercially distributed outside of the Marketplace", that is, **non-Marketplace** distributed apps. "Internal customer-built applications are not impacted" and keep 50+/min and up to 1,000 objects ([changelog](https://docs.slack.dev/changelog/2025/05/29/rate-limit-changes-for-non-marketplace-apps), certain). A ChatKeeper app is created from a manifest inside the user's own workspace and is never distributed, so it should count as internal: **inferred; live gate G2** (PR 1): on a newly created app, `conversations.history` with `limit=200` returns more than 15 messages and 10 calls in one minute are not refused.

**What went wrong in rc.11:** open pages call Slack. Home polls every 5 s and probes every 10 s; the new Workflow screen re-runs its whole handler every 5 s and refetches the directory every minute (`users.list` all pages, `conversations.list` twice, `emoji.list` twice); wizard step 2 has no cache at all. `users.list`, `conversations.list` and `emoji.list` are Tier 2, so two open tabs are enough to hit 429.

**Rule: a page view or page poll never calls Slack.** Pages read a local snapshot. A page that finds a snapshot older than its "kept for" time still answers from the old value and at most *asks* for a refresh; refreshes run in the background, one at a time per kind, and at most once per "kept for" time **no matter how many pages or tabs are open**. One refresh of a list is one full paginated read (200 per page; `conversations.list` and `users.conversations` each have their own pages), so its number of calls follows the size of the workspace, never the number of viewers. With no page open and nothing expiring, only the capture worker talks to Slack.

| Data | Methods (tier) | Kept for | Refreshed early by |
|---|---|---|---|
| Identity, app id | `auth.test` (special), `bots.info` (T3) | 10 min / until the token changes | token paste, a 401-class error |
| Plan, team name | `team.billing.info`, `team.info` (T3) | 6 h | "Check again", finishing the "Update the app" panel |
| Admin level | `users.info` (T4) | 10 min | "Check again" |
| People and bots | `users.list` (T2) | 1 h | "Refresh list" in the picker; unknown id → one `users.info` |
| Channels | `users.conversations` (T3), `conversations.list` (T2) | 5 min | joining a channel, `channel_*`/`member_joined_channel` events, "Refresh list" |
| Custom emoji | `emoji.list` (T2) | 1 h | `emoji_changed` event, "Refresh list" |
| Health | `conversations.info` (T3) | 2 min | Check now |
| Thread capture | `conversations.history`/`replies` (T3), `files.info` (T4) | not cached | — |
| Writes | `reactions.add` (T3), `reactions.remove` (T2), `chat.delete` (T3), `chat.postMessage` (special, ~1/s per channel) | — | — |

Implementation is **staged**, so the smallest safe part ships first:

| Stage | PR | What | Not yet |
|---|---|---|---|
| A (minimum) | 1 | The refresher in `internal/plugins/slack/snapshot.go` writing to the in-memory `FactStore` (contract in 4.2), keyed by (workspace, kind); single-flight per key; serve-old-while-refreshing; every page reads only the snapshot; the existing per-token cooldown in `web.go` stays and publishes its state (`RateState`) for the slow-down line. | A restart refetches each kind once. No budget beyond single-flight and the cooldown. |
| B | 1b | Snapshots persisted in the independently versioned disposable `state/snapshots.json` cache (a second `pluginapi.FactStore`, 4.2; no app.db migration), so a restart inside the "kept for" time refetches nothing; a per-method budget at half the published minimum, with user actions served before background refreshes; polling capture spaces `conversations.history` so channels × calls stays under 25/min and stretches the interval (and says so) when there are too many channels. **Refined after the release gate went red (#100):** the routine check of every channel, the one the timer starts, is what uses an allowance up (it reads every marked thread again), so it gets four fifths of it at an even pace (Tier 3: eight reads together, then one every 5 s) and the rest is kept for what somebody waits for: a new reaction, a deletion that is due, the first check after a change to the workflow. A deletion that is due is read inside a check that is under way, between two threads, and is looked for every 5 s. A call never waits longer than its capture step may take: such a wait is refused and tried again on the next check. `auth.test` has an allowance per minute and is never spaced a second apart. One 429 is answered by its Retry-After; a second within ten minutes halves the allowance, which doubles back after ten quiet minutes. A thread whose read is refused during a check (several changes in a row, or a slow-down, use the minute up) is read again later in the same check, after 10 s pauses and for at most 80 s, so the check ends complete instead of being left to the timer. | — |
| C | 9 | 30-minute live soak on a real workspace (4.4). | — |

Stage A alone fixes what the owner saw in rc.11; B makes it hold across restarts and large workspaces. If G2 fails, B's history budget becomes 1 call/min with pages of 15 and the UI recommends the App-Level Token more strongly (4.5).

**When Slack does rate-limit us**, Home and Activity show one calm line, never an error page:

> ⏸ Slack asked ChatKeeper to slow down. It will continue at 3:42 PM (in 40 seconds). Nothing is lost; marked threads are saved as soon as it resumes.

If it happens more than 3 times in 10 minutes the line adds: "This usually means ChatKeeper watches many channels without the App-Level Token. **Make it instant**". Activity records each pause with the method in the technical detail.

### 1.3 Folder picker

A browser cannot hand a web page the absolute path of a folder, and the Mac app is a menu-bar app that opens the system browser (no embedded webview), so the picker has to be opened by a local process.

- **Mac app (desktop mode):** the page posts to `POST /api/desktop/pick-folder` (session + CSRF, desktop mode only; routed as a page endpoint in PR 0, so a browser session is what opens it, and the launcher's bearer token is accepted as well for the fallback below). The server runs the system "choose folder" dialog (`osascript -e 'POSIX path of (choose folder with prompt "Where should ChatKeeper keep saved threads?" default location …)'`), waits, and returns the path or "cancelled". No new entitlement, no Swift change. **Inferred to work; live gate G6 in PR 8** (dialog comes to the front; cancel; a path with spaces and non-ASCII). **Fallback if the dialog opens behind the browser:** the page opens `chatkeeper://pick-folder?nonce=…`, the Swift app shows `NSOpenPanel` and posts the result to the same endpoint with its bearer token.
- **Server mode / Linux / Windows:** an in-page folder browser backed by `GET /api/folders?path=` (admin session; lists sub-folders only, never files; starts at the data folder; "New folder" button). The typed path remains available behind "Type a path instead".
- **Both:** before moving, the server checks the folder exists or can be created, is writable, is not inside the current archive, and has enough free space, and says the result in words: "✓ 2.1 GB free, 340 MB needed". The move itself is the existing copy-verify-switch in `archive_move.go`.

---

## 2. Information architecture

**Navigation:** `Home · Workflow · Saved threads · Activity · Settings` (+ `Sign out` in server mode only; the Mac app has no accounts, so the link is not shown). `layout.html` shows it when `.SignOut` is set; `render` sets that from `showSignOut(page)` in `web/auth.go` (PR 8), which today says yes whenever someone is signed in. PR 8 changes that function and never the frozen layout.

| Page | URL | Replaces | Purpose |
|---|---|---|---|
| Home | `/` | Home | Is it working? What just happened? What needs me? |
| Setup | `/setup/…` | 3-screen wizard | Connect Slack → Your workflow → Try it |
| Workflow | `/workflow` (`/rules` redirects) | Rules | The sentence, and the trigger → steps editor |
| Saved threads | `/threads` (`/view`, `/search` redirect) | Search + viewer | Browse, search, read threads the way Slack shows them |
| Activity | `/activity` (`/logs` redirects) | Logs | What ChatKeeper did, in words; technical log one click away |
| Settings | `/settings` | Settings, Integrations, Advanced | Slack connection · Folder · Workflow Builder · Advanced |

Words: "workflow" (not rule), "User OAuth Token / Bot User OAuth Token / App-Level Token" (Slack's exact names; not "your token", "cleanup token", "xapp"), "saved" (not archived), "Activity" (not logs), "folder" (not path/archive). Banned outside Activity's technical view: ids, raw timestamps, scope names, JSON, "Socket Mode", "manifest", "plugin", "polling", "epoch". One exception: the "Update the app in Slack" panel (1.1) may say "App Manifest" and show the lines to add, because the user has to find that page and paste those lines.

**Unavailable pattern** (one shared partial, `{{template "unavailable" .Capability}}`):

```
┌ Workflow Builder steps                               Not available ┐
│ Workflow Builder steps need a paid Slack plan. Your workspace is   │
│ on Free. The built-in workflow does the same job.  [Open Workflow] │
└────────────────────────────────────────────────────────────────────┘
```

### 2.1 Home

```
ChatKeeper                  Home  Workflow  Saved threads  Activity  Settings

Acme                                             ● Working · instant
When you react with 🗄️ in all channels ChatKeeper is in, ChatKeeper saves
the whole thread and deletes it from Slack after 1 minute.   [Edit workflow]

⚠ ChatKeeper can't delete in #family: you're not in that channel.     [Fix]

Recent                                                  [See all activity]
“Deploy checklist for Friday” · #general · 2 min ago
   Saved ✓  File ✓  Deleting in 40 s ⏳                    [Keep in Slack]
“Lunch order” · #general · 1 h ago
   Saved ✓  File ✓  Deleted ✓ (4 messages)               [Open saved copy]

[+ Add another workspace]
```

- Status words: `Working · instant`, `Working · checks every 2 minutes` + link **Make it instant**, `Paused`, `Slowed down by Slack · continues 3:42 PM`, `Needs attention`, `Not connected`.
- At most two notices, worst first, each one sentence + one button, all from the capability report (1.1) and health.
- The hero ("Your threads, kept safe") shows only before the first workspace exists. "Add another workspace" moves below the card.
- Reads only local state. Poll every 5 s stays, but touches no Slack method.

### 2.2 Setup (three screens, same as today, simpler inside)

**Screen 1 · Connect Slack**

```
Step 1 of 3 · Connect Slack

1  Create the ChatKeeper app in Slack                [Create Slack app ↗]
   In Slack: pick your workspace → Next → Create → Install to Acme → Allow.

2  Copy the tokens Slack shows and paste them here.   [Open the token page ↗]

   User OAuth Token                                  Where is this? ↗
   [ xoxp-…                                    ]  ✓ You (Ana) · admin
   Lets ChatKeeper delete threads you mark.

   Bot User OAuth Token                              Where is this? ↗
   [ xoxb-…                                    ]  ✓ ChatKeeper in Acme
   Lets ChatKeeper read and save threads.

   App-Level Token · optional                        Where is this? ↗
   [ xapp-…                                    ]  Add later
   Makes ChatKeeper instant. Without it, it checks every 2 minutes.

   Your Slack plan: Free
   ✓ Save threads   ✓ Delete from Slack   – Instant (add the App-Level Token)
   – Workflow Builder steps: need a paid Slack plan. You don't need them;
     the built-in workflow does the same job.

                                                              [Continue]
▸ What will ChatKeeper be able to do?    ▸ Set up with an AI agent
```

- Same order, same labels, same field look as Slack's "OAuth Tokens" box (#84). Each field accepts **any** token: a token pasted in the wrong field moves to the right one with "Moved to Bot User OAuth Token". Pasting two or three at once fills all fields. So there is still no wrong place to paste.
- "Where is this? ↗" and "Open the token page ↗" are generic (`api.slack.com/apps`) until one token is accepted; then they deep-link to this app's settings (`AppSettingsURL`): the `oauth` page for the two OAuth tokens (generic link plus the words "OAuth & Permissions" until G3 passes), the `general` page for the App-Level Token, with the 3-step popover ("Basic Information → App-Level Tokens → Generate, add `connections:write`").
- The plan/capability block appears the moment the Bot token is accepted (1.1). **Continue** needs only the Bot token.
- Removed from this screen: the permission card's scope names (kept behind the collapsed link), all mention of manifest/Socket Mode.

**Screen 2 · Your workflow**: the new Workflow screen's summary + editor (2.3) with the consent block ("Threads you mark will be deleted from Slack after they are saved. **[Keep this on]** [Save only]"). **Screen 3 · Try it**: unchanged.

Budget (#82): ≤ 3 minutes, ≤ 15 clicks, 2 pastes (3 with instant), 0 typed characters, 0 jargon words from the banned list.

### 2.3 Workflow

Summary first (read-only sentence), editor below, laid out like Workflow Builder: one trigger card, then step cards joined by a line.

```
Workflow · Acme                                         ● On   [Pause]

When you react with 🗄️ in all channels ChatKeeper is in, ChatKeeper saves
the whole thread to your ChatKeeper folder, marks it 📥, and deletes it
from Slack after 1 minute.

┌ ⚡ Starts when ─────────────────────────────────────────────────────┐
│ Someone reacts with   [ 🗄️ file_cabinet ▾ ]                         │
│ Who                   [ You (Ana) ▾ ]                               │
│ Where                 [ All channels ChatKeeper is in ▾ ]           │
└─────────────────────────────────────────────────────────────────────┘
          │
┌ 1  Save the thread ────────────────────────────────────── [● on] ───┐
│ Every message, reply and file, to  ~/ChatKeeper/Acme   [Change…]    │
└─────────────────────────────────────────────────────────────────────┘
          │
┌ 2  Make a thread file ─────────────────────────────────── [● on] ───┐
│ One readable file per thread:  [ Markdown ▾ ]                       │
└─────────────────────────────────────────────────────────────────────┘
          │
┌ 3  Mark it in Slack ───────────────────────────────────── [● on] ───┐
│ When saved, react with            [ 📥 inbox_tray ▾ ]               │
│ While waiting to delete, show     [ ⏳ hourglass ▾ ]                │
└─────────────────────────────────────────────────────────────────────┘
          │
┌ 4  Delete it from Slack ───────────────────────────────── [● on] ───┐
│ After  [ 1 minute ▾ ]   · Remove your reaction in that time to keep │
│ the thread.                                                         │
│ ChatKeeper checks the saved copy first. A thread it can't delete    │
│ completely is left whole in Slack.                                  │
└─────────────────────────────────────────────────────────────────────┘

[Save changes]   Unsaved changes are not active yet.

Using Slack Workflow Builder instead?  [Workflow Builder steps →]
```

- **One fixed workflow, not a builder.** Steps cannot be added, removed or reordered; every step has a switch, Save included. Steps 2 to 4 work from the saved copy, so they need Save on: turning Save off turns them off with it (the notice names them), and each says so next to its switch ("Delete needs Save on, so nothing is deleted without a saved copy"). With every step off the sentence reads "ChatKeeper does nothing: every step is off." and Home shows the workspace as paused. Order is fixed because safety depends on it (save → verify → delete). This is stated nowhere; it simply has no drag handles.
- **Who** (#91): `You` · `You and these…` · `Anyone`. The list has two tabs, **People** and **Apps & bots** (bots carry an `APP` badge like Slack), with a search box. Choosing a bot shows: "**Deploy Bot** will be able to save *and delete* threads by reacting. Only add apps you control." With `Anyone`, the existing rule holds: everyone's reaction saves; only you and the chosen people/apps delete. Empty tab: "No other people in this workspace yet." / "No apps or bots in this workspace yet."
  - A chosen bot is treated exactly like a chosen person: its user id joins the same delete-approval list, and every existing safety rule applies to it unchanged (adopted default, section 5).
  - ChatKeeper's own bot is never listed and is refused on save: its 📥 and ⏳ would otherwise start the workflow.
  - Adding or removing a bot changes who may delete, so it starts a new delete epoch like any other rule change: reactions the bot made **before** it was allowed never delete anything. What happens to threads already waiting is defined in section 3 (#95).
- **Emoji picker** (#92), one component used by all three emoji fields:

```
┌ [🔍 Search all emoji                    ] ┐
│ 🕘 😀 🌿 🍔 ✈ ⚽ 💡 ☮ 🏁  ◆ (custom)      │
│ Frequently used                           │
│ 🗄️ ✅ 👀 🗑️ 📥                            │
│ Smileys & people                          │
│ 😀 😃 😄 😁 😆 😅 🤣 😂 🙂 …               │
│ Acme (custom)                             │
│ :shipit: :party-parrot: …   [Refresh list]│
└───────────────────────────────────────────┘
```

  Search matches names and keywords ("cab" → 🗄️). "Frequently used" = the emoji in this workflow plus the ones most used in the saved threads (computed locally; Slack has no API for a person's frequent emoji, so we do not claim it is theirs). Custom emoji come from the snapshot. No skin-tone control, no "Add emoji" (out of scope). Keyboard: arrows, Enter, Esc. The trigger field keeps the warning "You've used ✅ on 14 threads here. Those are left alone."
- **Status reactions** (#94): step 3. The three emoji must differ; picking the trigger emoji as a status emoji is refused with "Choose a different emoji; this one starts the workflow." Config keys already exist (`workflow.notify.reaction`, `workflow.delete.marker`).
- **Changing the workflow while threads wait** (#95): see section 3.
- **Workflow Builder steps** live in Settings; one link at the bottom, hidden with its reason when unavailable.

### 2.4 Saved threads

Slack's layout: channels on the left, threads in the middle, one thread open like Slack's thread view. Light or dark follows the app theme; shapes, spacing and badges follow Slack.

```
Saved threads · Acme        [🔍 Search saved threads                     ]

Channels          # general                                       32 saved
# general   32    ─────────────── Tuesday, September 22nd ────────────────
# prs       18    ┌──┐ Deploy Bot  APP  4:13 PM
# team-notes 4    │DB│ Deploy checklist for Friday
                  └──┘ 🗄️ 1  📥 1    💬 3 replies · Deleted from Slack ✓
                  ┌──┐ Ana  5:22 PM
                  │ A│ Lunch order: who wants what?
                  └──┘ 🗄️ 1          💬 4 replies · Still in Slack ↗
```

Open thread:

```
‹ # general        Thread · saved Sep 22 at 4:20 PM · Deleted from Slack ✓
┌──┐ Deploy Bot  APP  4:13 PM
│DB│ Deploy checklist for Friday — *bold*, `code`, links and @mentions
└──┘ rendered as in Slack
     📎 checklist.pdf (120 KB)   [image thumbnails inline]
     🗄️ 1  📥 1
── 3 replies ─────────────────────────────────────────────────────────
┌──┐ Ana  4:15 PM
│ A│ Done on staging.                                        ✅ 2
└──┘
[Download thread file]   [Open folder]            ▸ Technical details
```

- Avatars: the person's picture, downloaded into the saved thread at save time (`image_72`); older saves and failed downloads show Slack-style coloured initials. Never loaded from Slack's servers when viewing (the copy must outlive Slack; the CSP stays strict).
- Per message: avatar, bold name, `APP` badge for bots, time (hover = full date), Slack formatting (bold, italic, strike, inline code, code blocks, quotes, lists, links, @mentions, #channels, emoji incl. custom), "(edited)", reaction pills with counts (hover = who), files (images inline, others as a chip).
- Missing pieces are said in place: "1 file could not be saved: Slack no longer has it."
- "Technical details" (collapsed) holds ids, digests, raw JSON links. Search replaces the Search nav item; results are thread rows with the matching line highlighted.

### 2.5 Activity

```
Activity · Acme     [ All ▾ ] [ Problems only ] [ Today ▾ ]  [🔍 thread or channel]

⚠ Needs you (1)
  “Q3 numbers” · #team-notes · today 2:10 PM                       [Why?]
  Saved ✓ · Kept in Slack: it has messages from 2 other people, and
  Slack only lets admins delete those.              [Ask an admin]

Today
  ▸ “Deploy checklist for Friday” · #general · 4:20 PM   Saved · File · Deleted
  ▾ “Lunch order” · #general · 3:02 PM                   Saved · Deleted
      3:02:10 PM  Ana reacted with 🗄️
      3:02:11 PM  Saved 5 messages and 1 file
      3:02:11 PM  Wrote Lunch-order.md
      3:02:12 PM  Marked 📥 and ⏳
      3:03:12 PM  Checked the saved copy, then deleted 5 messages from Slack
  ⏸ 3:40 PM  Slack asked ChatKeeper to slow down for 40 seconds.
  ● 9:00 AM  ChatKeeper started · instant

[Check now]                         ▸ Technical log   [Download for support]
```

- Unit = one thread run (grouped), newest first, plus system events (started, paused, slowed down, token problem). Filters: workspace (only when there are two), All / Problems only / Waiting for your OK, date, text. Waiting for your OK lists every thread whose delete waits for the person, read from the whole queue rather than the recent runs, 25 to a page, newest first, each with Keep and Delete now; Keep all keeps the whole queue in one click, and Delete all goes through the brake (more than 20 at once pause until the person chooses Delete them). Home says how many are waiting and links there.
- Every problem has the cause in words and one fix button; the same sentences as Home.
- "Technical log" (collapsed) is today's raw view with level filter; tokens redacted as today.

### 2.6 Settings

```
Settings · Acme

Slack connection                                    ● Connected · Free plan
  User OAuth Token       xoxp-…a1b2   ✓ You (Ana) · admin   [Replace] ↗
  Bot User OAuth Token   xoxb-…c3d4   ✓ ChatKeeper          [Replace] ↗
  App-Level Token        Not added    Makes it instant      [Add]     ↗
  [Check again]   [Update the app in Slack]      (shown only when something is missing)

Folder
  Saved threads are kept in  ~/ChatKeeper/Acme (340 MB)
  [Open folder]  [Change folder…]

Slack Workflow Builder                                       Not available
  Workflow Builder steps need a paid Slack plan. Your workspace is on
  Free. The built-in workflow does the same job.          [Open Workflow]

▸ Advanced
    Pause ChatKeeper for this workspace                         [Pause]
    Remove this workspace (saved threads stay on disk)          [Remove…]
    Settings file: <path>   [Reload]        (server mode: Admin password)
```

- **Tokens** (#84, #88): Slack's names, Slack's order, last 4 characters only, each with its own ↗ deep link and its own reason line on hover/tap: "Lets ChatKeeper delete threads you mark. Slack only lets admins delete other people's messages." "Cleanup token" disappears from every label and message.
- **"What ChatKeeper needs from Slack"** (#87) is removed. Its job is done by the ✓ lines above and by capability notices that name the missing thing and link to the fix. The full permission list stays only behind "What will ChatKeeper be able to do?" on Connect.
- **Plugins list** (#86): not rendered while one platform is registered (`len(plugins) < 2`); platform chooser already skipped. Settings file path and Reload move under Advanced.
- **Admin password** (#85): **removed in desktop mode** (handler returns 404, form not rendered, Sign out not shown); the launch link is the sign-in. Server mode keeps it under Advanced and it is covered by an end-to-end test (change → all sessions signed out → old password refused → new one works).
- **Workflow Builder** (#83) is one card with five states. A paid plan and an App-Level Token do **not** make it Ready; the app must carry the steps and Slack must have shown they are registered.

| State | When | Card shows |
|---|---|---|
| Not available | plan `free` | the unavailable pattern above |
| Needs the App-Level Token | paid, no token or no live connection | "Workflow Builder steps need the App-Level Token." [Add it] |
| Add the steps | paid, connected, update panel not finished for the current steps | "Your Slack app doesn't have ChatKeeper's steps yet." [Update the app in Slack] → the panel from 1.1 with the step lines (`functions`, `function_runtime: remote`, `org_deploy_enabled: true`, `function_executed`, interactivity) as the `+` lines, Copy, the App Manifest link, then Reinstall |
| Almost ready | panel finished; no `function_executed` seen for the current steps | "Almost ready. Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here." [Open Workflow Builder ↗] [How to add a step (3 pictures) ↗] |
| ● Ready | a `function_executed` event for a ChatKeeper step has arrived since the update | the card below |

```
Slack Workflow Builder                                      ● Ready
  Use ChatKeeper as steps inside your own Slack workflows.
  [● on] Run workflow steps
  Steps you can add in Slack: Archive thread · Save thread file · Delete thread
  [Open Workflow Builder ↗]   [How to add a step (3 pictures) ↗]
  ⚠ Last run failed: the step has no message link. In Slack, edit the step
    → Message link → {} Insert a variable → Link to message.
```

  - **Why the event is the proof.** Slack has no API that lists an app's registered steps, and ChatKeeper cannot read the app's manifest (that needs a separate configuration token we do not ask for). Slack sends `function_executed` only to an app whose function is used as a step, so the first one is certain evidence that the steps exist, the event is subscribed and the connection delivers it. ChatKeeper stores "verified" together with a fingerprint of the step list; a ChatKeeper update that changes the steps returns the card to "Add the steps" with only the changed lines.
  - "Almost ready" is honest about the remaining work: the user's first run *is* the check. That first run is handled normally (it is a real step run, with its Confirm button). If no event arrives within 10 minutes of a workflow being published, the card adds: "Nothing arrived yet. In Slack, check that the step is from ChatKeeper and the workflow is published. [Check the app again]".
  - "Run workflow steps" turns **on** at the moment the user finishes the update panel (otherwise the first event would be refused) and stays on at Ready. A downgrade to Free, a removed token or a lost connection moves the card back to the matching state and says why.
  - Inputs/outputs tables, the YAML and the long explanations move to `docs/slack-workflow-steps.md` behind "How to add a step". The built-in workflow and builder steps can both be on; a thread already handled by one is not handled twice (existing run de-duplication).

---

## 3. Decisions per issue

| # | Decision |
|---|---|
| #80 | **Being built** on `fix/xapp-missing-hint`; not duplicated. v2 folds its hint into the `instant` and `builder_steps` capabilities and uses the name "App-Level Token". The scaffold PR starts after it merges. Two follow-ups from live testing land in PR 9: the five-state card (steps are "Ready" only after registration is verified, 2.6); the message-link error wording above. |
| #82 | **Build.** Same three screens; fewer concepts: Slack's own token names, exact deep links, capability block, no scope names, banned-word list enforced by the harness. We cannot remove the "create app + install" clicks without hosting a shared Slack app (a hosted OAuth service is out of scope for a self-hosted product). |
| #83 | **Build.** One card (2.6); reference moves to docs. |
| #84 | **Build.** Three labelled fields in Slack's order; any field accepts any token (2.2). |
| #85 | **Remove in desktop mode**; keep and test in server mode (adopted default, section 5). |
| #86 | **Build.** Hide plugin list and platform words while one plugin exists; settings file under Advanced. Architecture unchanged. |
| #87 | **Remove the section**; replace with capability notices tied to a fix. |
| #88 | **Build.** Rename to "User OAuth Token", one-line reason, deep link to this app's `oauth` settings page (1.1 explains why the URL differs from the one in the issue). The config key `cleanup_token` stays (no migration); only labels change. |
| #89 | **Build.** Native dialog on the Mac app, in-page folder browser elsewhere, validation before the move (1.3). |
| #90 | **Build.** This document: new nav, Slack's words, one action per screen, the unavailable pattern. Visual polish stays within the existing dark theme and CSS; no framework. |
| #91 | **Build.** Apps & bots tab with an explicit "can delete" warning; a chosen bot may delete (adopted default, section 5). Default stays "You". Safety of the change is specified under #95 below. |
| #92 | **Build.** Search, categories, frequently used (local), custom emoji. No skin tones, no GIFs, no "Add emoji". |
| #93 | **Build**, staged. Capability report at token paste; pages never call Slack; slow-down line with resume time (PR 1). Persistence and budgets follow in PR 1b (1.1, 1.2). |
| #94 | **Build.** Two emoji fields in step 3; keys exist, UI only, plus the "must differ" check. |
| #95 | **Build**, see below. |
| #96 | **Build.** Page renamed Workflow, sentence kept, trigger → steps editor with fixed steps (2.3). Not a free-form builder: reordering would let delete run before save. |
| #97 | **Build.** Slack-like viewer; avatars saved at save time, initials for older threads (2.4). |
| #98 | **Build.** Activity page grouped by thread, plain events, filters, fixes; technical log collapsed (2.5). |
| #99 | **Build.** Three sections + Advanced (2.6). |

**#95 in detail (and what #91 adds to it).**

*Today.* `epochSignature` covers the trigger, the delete approval (emoji and who), "reactions on replies count" (`InThread`) and the channels. Any change starts a new delete epoch: every channel is unarmed, the next complete scan records every already-approved thread in `delete_baseline` so it is kept, and `cancelPendingDeletes` keeps every waiting thread with "the rule changed before it was deleted". This is what guarantees that only reactions made *after* a rule exists can delete. Choosing a bot in Who changes the approval list, so it goes through exactly this path.

*The problem.* A waiting thread is different from an old reaction: someone allowed to delete marked it under a valid rule and its timer is running. Throwing it out is the bug in #95.

*New behaviour: carry a waiting thread into the new epoch, one thread at a time, and only on evidence both rules accept.* When the epoch changes, each thread whose delete is pending under the **immediately previous** epoch is re-checked. It is carried only if every line holds:

1. Delete is on in the new workflow.
2. Its channel is watched by the old rule **and** the new rule.
3. Its approval is already known to be new under the old epoch. It has no `delete_baseline` row, **and** either its channel was armed in the old epoch **or** the thread holds a carry record for the old epoch (below). The second form is what lets a thread survive a second and third change: a carry never arms a channel, so after one change the carry record is the only evidence, and it is accepted as such.
4. The stored thread is still approved under the **intersection rule**: an approval emoji that is in both the old and the new rule, added by someone (person or bot) who may delete under both. This is evaluated with the existing `approved()`/`cleanup.ThreadApproved` on a rule built from the two, not with new matching code. For a thread that already holds a carry record, only the reactions listed in that record's `authorizers` are given to the check; nothing else on the thread can count.
5. In-thread setting: if "reactions on replies count" is off in either rule, only an approval on the first message counts. Turning it off keeps a thread approved only on a reply; turning it on carries a thread approved on its first message.
6. Capture mode changed (instant ↔ checks every 2 minutes) while replies count: carried only when the approval is on the first message, which both modes see.

Line 4 is what makes bots safe. Allowing **Deploy Bot** never makes the bot's earlier reactions count, for waiting threads or any others: a waiting thread is carried only on the strength of someone who could already delete. Removing a person or bot keeps the threads only they approved. The previous rule is stored with the epoch (new column `delete_epochs.rule`, JSON of the signed fields); an epoch written before this change has no stored rule and carries nothing, which is today's behaviour.

*The carry record.* One row per carried thread, in `delete_carried` (migration `012`), primary key `(workspace, channel, root)`:

| Column | Meaning |
|---|---|
| `epoch` | The epoch this record is evidence for. Always the current one after a carry. |
| `origin_epoch`, `origin_rule` | The epoch in which the delete was scheduled (its channel was armed then) and that epoch's rule, as JSON of the signed fields. Copied unchanged through every later carry. |
| `authorizers` | The **original approval**: JSON list of `{emoji, actor, message_ts}`, one per reaction that justified the carry. Slack reports no time for a reaction when it is read back, so a reaction is identified by who, which emoji and which message. |
| `hops` | 1 after the first carry, +1 for each later one. Shown in the technical log only. |

*How successive changes chain (A → B → C → …).* A is the epoch in which T was scheduled; its channel was armed.

- **A → B.** Evidence for line 3 is the armed channel. `authorizers` = every reaction on the stored thread that approves under A **and** under B. If the list is empty T is kept with its reason; otherwise a record is written with `epoch = B`, `origin_epoch = A`, `origin_rule = rule(A)`, `hops = 1`.
- **B → C.** T's channel is unarmed in B (unless a scan has armed it since; either is fine). Evidence for line 3 is the record with `epoch = B`. New `authorizers` = the old list, minus every reaction that does not approve under C. Empty: kept. Otherwise the same row is rewritten in the same transaction: `epoch = C`, `hops = 2`, origin columns untouched.
- **C → D and later:** the same step again. There is no limit on the number of hops and no dependence on the worker or a scan running in between.

Two properties follow and are tested. The list **only shrinks**: a reaction dropped at one change never returns, even if a later change allows its author again (deliberately strict; the author can react again). And a reaction that was **not** in the list at the first carry can never enter it, so no later change can promote an old reaction of a newly allowed person or bot.

A record whose `epoch` is not the previous epoch is not evidence (it can only be left over from a crash and is removed with the other stale rows).

*What a carried thread keeps.* Its delete state is preserved exactly; only the epoch id is rewritten:

| State when the rule changed | After carry |
|---|---|
| `scheduled` (in the undo window) | same deadline, same ⏳ marker; deleted once at the original time |
| `held` (the brake paused it: more than 20 waiting) | still held; the brake row and its count are untouched; "Delete them" / "Keep them all" still decide it |
| released (a person already chose "Delete them" or "Delete now") | still released; the brake is not asked again |
| `failed`, will retry | same attempt count and next retry time |
| `failed` for good (waits for the reaction to be re-added) | not pending, so not carried and not changed; as today only its marker is removed |
| waiting for the legacy minimum age | same; still outside the brake's count |

*Atomic, and nothing else is armed.* Carrying is per thread and never arms a channel. In **one SQLite transaction**, under `builtin.mu` and `epochMu`: write the new epoch row (every channel unarmed, as today); for each carried thread write its carry record (insert on the first carry, rewrite on a later one) and rewrite its `steps.delete.epoch`; mark every other pending delete kept with its specific reason and remove its carry record if it had one; remove any record left with an older epoch. A crash leaves either the old epoch (the whole check runs again at start) or the complete new one; never a thread that is half carried.

- `deleteAllowedNow` accepts a thread when the channel is armed **or** the thread has a carry record for the current epoch. All its other checks stay. A thread with a carry record is additionally held to its carry authorization (next point) **for as long as the record exists, also after a scan has armed its channel**.
- Baselines are reconciled in the same step: the scan that later arms the channel, and a re-archive of the thread (`deleteArchived`), skip the baseline insert for a thread with a current carry row. Without this the carried thread would be baselined as "approved before the rule" and kept. Every *other* approved thread in that channel is baselined exactly as today, so nothing unrelated becomes deletable, including saved threads that carry a newly allowed bot's old reaction.
- A carry record is removed when its delete finishes or is kept. Records are evaluated for the new epoch first and stale ones removed after, inside the same transaction, so the evidence a second change needs is never deleted before it is read.
- **Carry authorization at the last moment.** The live re-read before deleting stays, but for a carried thread the current rule alone is not enough. The reactions read from Slack are first reduced to those listed in `authorizers`; the delete proceeds only if what is left approves under **both** `origin_rule` and the current rule (the existing `approved()` on the rule built from the two). Example of what this stops: Ana approved T; the rule then also allows Deploy Bot, whose reaction from last week is on T; Ana removes her reaction. Under the current rule alone the bot's old reaction would delete T. Here it is not in `authorizers`, so T is kept.
- When the carry authorization is gone the thread is kept ("Kept in Slack: Ana's reaction was removed."), its record is removed, and in the same transaction a `delete_baseline` row is written if any other reaction on it approves under the current rule. From then on it is an ordinary thread approved before the rule: only a reaction added afterwards deletes it. A thread without a carry record is re-read with the current rule, as today.

*Kept, with a specific reason instead of the generic one:*

- "Kept in Slack: Delete was turned off." · "Kept in Slack: #general is no longer watched."
- "Kept in Slack: the workflow now uses 🗑️ and this thread has 🗄️. React with 🗑️ to delete it."
- "Kept in Slack: Ana can no longer delete with a reaction." · "Kept in Slack: Deploy Bot can no longer delete with a reaction."
- "Kept in Slack: Deploy Bot reacted before it was allowed to delete. A new reaction from it will delete the thread."
- "Kept in Slack: the reaction is on a reply, and replies no longer count."
- "Kept in Slack: Ana's reaction was removed." (at the last-moment check; if someone else's older reaction is still there: "… Deploy Bot's reaction was there before the workflow changed and does not count. A new reaction from it will delete the thread.")

A longer or shorter wait applies to new threads; waiting threads keep their deadline (shortening must not surprise anyone watching ⏳). Changing only the status emoji, thread file or folder never touched the epoch and still does not.

*Regression cases (PR 4's table test; each asserts the outcome, "exactly once", and the same result after a restart in the middle):*

| # | Change while thread T waits | T | Everything else |
|---|---|---|---|
| R1 | Add Deploy Bot to Who; T approved by Ana | deleted at the original deadline | thread U (saved, not waiting, has the bot's old 🗄️) is baselined and kept; no channel armed by the carry |
| R2 | Remove Deploy Bot; T approved only by the bot | kept: "Deploy Bot can no longer delete…" | — |
| R3 | Remove Ana and add Deploy Bot in one save; T has Ana's and the bot's earlier reaction | kept: "Deploy Bot reacted before it was allowed…" | — |
| R4 | Remove Ana; T approved by Ana and by Ben, who stays allowed | deleted | — |
| R5 | Who: You → Anyone (or back) | deleted when the approver may delete under both | others' reactions still only save |
| R6 | Replies count: on → off; T approved on a reply | kept: "the reaction is on a reply…" | — |
| R7 | Replies count: on → off; T approved on the first message | deleted | — |
| R8 | Replies count: off → on | deleted | old reply reactions on other threads are baselined, never deleted |
| R9 | Emoji 🗄️ → 🗑️ | kept, with the "React with 🗑️" reason | — |
| R10 | Add a second emoji; T has the first | deleted | — |
| R11 | Remove T's channel | kept: "no longer watched" | — |
| R12 | Add #other | deleted | #other starts unarmed; its already-marked threads are kept |
| R13 | T is `held` by the brake | still held; count unchanged; "Delete them" deletes it, "Keep them all" keeps it | the brake neither trips nor clears because of the change |
| R14 | T was released by a person | deleted without a second question | — |
| R15 | T is `failed`, retrying (attempt 2) | retried at its planned time as attempt 3 | — |
| R16 | T failed for good | unchanged; only the ⏳ marker is removed | — |
| R17 | Two changes before the worker runs (A → B → C) | carried only if it passes A∩B and then, with only the surviving authorizers, B∩C | — |
| R18 | Crash between the epoch write and the carry rows | after restart: old epoch and re-evaluated, or new epoch complete | no thread deleted twice, none half carried |
| R19 | New reply arrives on T after the carry (re-archive) | no baseline row is created for T; the existing new-reply handling applies | — |
| R20 | Reaction removed in Slack after the carry (T's only approval) | kept by the live re-read: "Ana's reaction was removed" | carry record removed |
| R21 | Capture mode changes, replies count | deleted if approved on the first message, kept if on a reply | — |
| R22 | Delete off, then on again | kept: "Delete was turned off" (nothing is carried across off) | new epoch, everything baselined |
| R23 | Epoch stored before this change (no stored rule) | kept with the generic reason, as today | — |
| R24 | ChatKeeper's own bot submitted in Who | save refused with a sentence | config unchanged |
| R25 | Gate 8: thread marked before the rule and never scheduled | never deleted | unchanged |
| R26 | Carry records after T is deleted or kept, and stale ones after the next epoch | removed | a record still needed as evidence for the next epoch is read before anything is removed |
| | **Successive changes** | | |
| R27 | Two edits that both keep T: add #other (A → B), then add a second emoji (B → C); T approved by Ana | deleted once, at the original deadline | after B, T's channel is unarmed and T has a record `epoch = B`; C accepts it; the record ends as `epoch = C`, `origin_epoch = A`, `hops = 2` |
| R28 | Three edits (A → B → C → D), all keep T; run three ways: no worker or scan in between; a scan arms T's channel between B and C; a restart between each | deleted once, at the original deadline, in all three | exactly one record throughout; `hops = 3`; origin columns never change |
| R29 | Two edits, the second removes the approver: add Deploy Bot (A → B), then remove Ana (B → C); T has Ana's reaction and the bot's from last week | carried at B on Ana; kept at C: "Deploy Bot reacted before it was allowed…" | the bot's reaction was never in `authorizers`, so C cannot use it |
| R30 | Three edits, narrowed then widened: T approved by Ana and Ben; remove Ana (B); add Ana back (C); then Ben removes his reaction | carried at B and C on Ben alone; kept at the last-moment check: "Ben's reaction was removed" | Ana's reaction does not return to `authorizers` |
| R31 | Two edits with unarmed channel and a new thread: after A → B, thread V in the same channel is marked for the first time; then B → C | T carried twice and deleted; V follows today's rules for its channel (deleted only if the channel was armed in B when it was marked) | the carry evidence of T is never used for V |
| R32 | Second edit turns Delete off (A → B carried, B → C off), then on again (D) | kept at C: "Delete was turned off"; nothing returns at D | record removed at C |
| R33 | Crash during the second carry (after the epoch row, before the record is rewritten) | after restart: epoch B with the record `epoch = B` intact, or epoch C complete | never a record pointing at a missing epoch that is treated as evidence |
| | **Carry authorization** | | |
| R34 | Add Deploy Bot; T has Ana's reaction and the bot's from last week; carried; **Ana removes her reaction** before the deadline | kept: "Ana's reaction was removed. Deploy Bot's reaction was there before…" | T gets a `delete_baseline` row; the bot removing and re-adding its reaction later deletes it |
| R35 | Who: You → Anyone; T has Ana's reaction and Carl's older one; carried on Ana; Ana removes hers | kept, as R34 | — |
| R36 | As R34, and a scan arms T's channel before the deadline | still kept | arming the channel does not lift the carry authorization |
| R37 | As R34, but Ana's reaction stays | deleted once at the original deadline | — |
| R38 | Carried on Ana and Ben; Ana removes hers | deleted (Ben is in `authorizers` and passes both rules) | — |
| R39 | A → B → C carried; at the deadline a reaction passes rule C but is not in `authorizers`, and the listed one is gone | kept | — |
| R40 | A → B adds a second emoji 🗑️; T carried on Ana's 🗄️; Ana swaps it for 🗑️ before the deadline | kept: `{🗑️, Ana}` is not the original approval | T is baselined; a later fresh reaction deletes it |
| R41 | Record with `origin_rule` unreadable or empty `authorizers` (damaged row) | kept with the generic reason | never deleted on the current rule alone |

---

## 4. PR plan

Eleven PRs. PR 0 goes first; PR 1–8 and PR 1b are then built **in parallel**, each in its own worktree and each needing only PR 0; PR 1b merges after PR 1; PR 9 closes and needs all of them (graph in 4.3). Built-in workflow work is PR 1–5; integrations come last (PR 9).

### 4.1 PR 0: what moves where

Today a handful of files would be edited by almost every PR, and four Go files hold functions that belong to two different PRs. PR 0 removes both problems **before** any feature work, so that afterwards no file has two owners. It is moves within the same package with no signature change, except the rows marked ◆, which are small behaviour-preserving refactors each covered by an existing test. A script compares every top-level function body before and after; only ◆ rows may differ.

**Go files in `internal/web`**

| Today | After PR 0 (contents) | Owner |
|---|---|---|
| `rules.go` (968 lines) | `workflow.go`: `rules`, `rulesView`, `sentence`, `legacySettings`, `legacySummary`, `pickWorkspace`, `back`, small helpers | PR 2 |
| | `workflow_apply.go`: `applyRule`, `ruleAction` (the one write path) | PR 2 |
| | `workflow_form.go`: the form field names as constants and the `workflowEditorView` struct (4.2) | frozen |
| | `directory.go`: `ruleDirectory`, `directory`, the before-saving readers `setupDirectory`, `requestDirectory`, `factSourceOf`, `forgetSetupFacts` (4.2; signatures frozen), `forgetDirectory`, `setupState`, `installerOf`, `shownInstaller`, `deleters` | PR 1 |
| `builtin_workflow.go` (904 lines) | `builtin_runner.go`: `builtinRunner`, `stepState`, `runState`, `loadRun`, `saveRun`, `saveRunTx`, `stepEnabled`, `anyStep`, `runBuiltin`, `builtinDue`, `builtinProcess`, `notify`, `deleteStep`, `deleteFailed`, `setMarker`, `saveExact`, `fail`, `ready`, `logStep`, `expandFolder`, `contentDigest`, `readSnapshot` | frozen |
| | `builtin_reconcile.go`: `builtinReconcile`, `cancelPendingDeletes`, `reconcileBuiltin` | PR 4 |
| | `builtin_match.go`: `rootMatches`, `threadMatches`, `approved` | PR 4 |
| `delete_safety.go` | unchanged, one owner | PR 4 |
| `delete_carry.go` (from #102) | unchanged, one owner | PR 4 |
| `simple_wizard.go` | `setup_connect.go`: `simpleSetup`, `workspaceSlug` | PR 5 |
| | `setup_workflow.go`: `simpleRule` (screen 2; renders the workflow editor) | PR 2 |
| | `setup_try.go`: `simpleTry` | PR 5 |
| | `template_funcs.go`: `simpleTemplateFuncs`, `delayLabel`, plus a `dict` helper ◆ | frozen |
| `settings.go` | `dashboard.go`: `dashboard`, `redirectToRules` | PR 1 |
| | `check.go`: `running`, `startCheck`, `checkPanel`, `renderCheckPanel` | PR 1 |
| | `settings.go`: `settings` | PR 8 |
| | `mode.go`: `DataRoot`, `ConfiguredMode`, `credentialReference` | frozen |
| `workflow_settings.go` | `advanced_settings.go`: the `/settings/advanced` branch and the archive-move form ◆ | PR 8 |
| | `builder_settings.go`: the Workflow Builder branch, `workflowProblems`, `workflowForm` ◆ | PR 9 |
| `app.go` | Routes wired once to named handlers (stubs call the old handlers): `/workflow`, `/threads`, `/activity`, `/settings/builder`, `/api/folders`, `/api/desktop/pick-folder`, `/api/emoji`, `/api/people`, `/api/facts/refresh`, `/api/app-update/check`; redirects from `/rules`, `/logs`, `/view`, `/search`. `openapi.json` updated once. | frozen |
| new `snapshot_store.go` | `newFactStore(db) pluginapi.FactStore`, returning the in-memory store ◆ (4.2); handed to plugins in `Env.Facts` | PR 1b |
| `migrations/` | `012-delete-carry.sql` is on `main` (#102; PR 4 owns it). PR 1b adds no app.db migration: `web/snapshot_store.go` owns a disposable, independently versioned `state/snapshots.json` cache; unreadable or newer cache files are deleted and rebuilt | as named |

So `builtin_workflow.go` no longer exists: PR 2 never needed it (its write path is `applyRule`, now in `workflow_apply.go`; the status-emoji keys are already read by the runner), and PR 4 owns the two files it changes. A PR that needs the frozen runner changed sends that as a tiny PR to `main` first.

**Go files in `internal/plugins/slack`**

| Today | After PR 0 (contents) | Owner |
|---|---|---|
| `cleanup_settings.go` (294 lines) | `directory.go`: `CleanupSetup`, `channelChoices`, and the member read split out as `fetchMembers(ctx, c) ([]map[string]any, error)` ◆ | PR 1 |
| | `people.go`: `person`, `memberLabel`, and `memberChoice(u map[string]any) (pluginapi.Choice, bool)`, the only place that decides who is listed and as what ◆ | PR 3 |
| | `delete_access.go`: `tokenKind`, `DescribeCleanupCredential`, `ownerName`, `TestCleanupCredential`, `testCleanupCredential`, `DeleteAccess`, `inspectCleanupCredential` | PR 1 |
| | `cleanup_guide.go`: `cleanupSteps` and the other instruction texts | PR 5 |
| `setup.go` (552 lines) | `manifest.go`: `AppManifest`, `CreateAppURL`, the scope lists; gains `team.billing:read` (after G1), with `scopes_test.go` and `examples/slack-app-manifest.yaml` | frozen |
| | `setup.go`: `SetupFlow`, `validateBot`, `validateApp`, `appTokenLinks`, `setupTrigger`, `setupChannels`, `authTest` | PR 5 |
| | `app_links.go`: `AppsURL`, `AppSettingsURL(team, app, page)`, `AppLinks`, `botApp`, `expectedApp`, `verifiedApp` | PR 5 (signatures frozen) |
| | `socket_check.go`: `SocketCheck`, `socketHandshake` | PR 1 |
| | `reactionChoices`, `ReactionNames` → `emoji.go` | PR 3 |
| `simple_setup.go` | `SetupPeople` → `directory.go`; `SetupRule`, `PostTestThread` stay | PR 1 / PR 5 |
| `live_failure.go` (from #81) | unchanged, one owner: `LiveFailure` | PR 1 |
| `plugin.go` | Gains its call sites and is then frozen: `saveAvatars(…)` in new `avatars.go` (no-op) ◆, `Capabilities(…)` in new `capabilities.go` (returns nothing) ◆, `Facts(…)`/`Refresh(…)` in new `snapshot.go` ◆, `newGate()` and `NextCapture(…)` below ◆ | PR 6 / PR 1 |
| new `snapshot.go` | `Facts`, `Refresh`: a pass-through to today's directory reads, so behaviour is unchanged until PR 1 replaces the body ◆ | PR 1 |
| new `gate.go` | `callGate` interface, the three priorities, `openGate` (lets everything through) (4.2) | frozen |
| new `budget.go`, `pacing.go` | `newGate()` returning `openGate`; `NextCapture` returning today's interval ◆ | PR 1b |
| `web.go` | The one function every Slack call goes through asks `gate.Wait` before sending and tells `gate.Observe` about a 429 ◆ (with `openGate`: no change). The existing cooldown stays. | PR 1 |
| `health.go` | unchanged, one owner | PR 1 |
| `workflow.go`, `workflow_confirm.go` | unchanged, one owner | PR 9 |

`cleanup_settings.go` no longer exists. PR 1 stores what `fetchMembers` returns (the raw member records) as the `people` fact and calls `memberChoice` each time `Facts` builds a list, so PR 3 can change who counts as a person or a bot without touching PR 1's files or its cache.

**Other shared files**

| File | PR 0 does | Rule afterwards |
|---|---|---|
| `templates/admin.html`, `rules.html`, `view.html`, `workflow-settings.html` | Split, glob-parsed, into `layout.html` (nav, shell); `pages/{home, setup_connect, setup_workflow, setup_try, workflow, threads, activity, settings}.html`; `partials/{workflow_editor, emoji_picker, people_picker, capabilities, unavailable, notice, recent, app_update, builder}.html`. | One owner per file (4.3). `layout.html` is frozen. |
| `static/app.css` | Keep as base; add empty `static/css/{workflow, threads, activity, settings, setup, picker}.css`, all linked from the layout. | Page styles go in the page's file. `app.css` is frozen. |
| `pkg/pluginapi/api.go`, new `pkg/pluginapi/facts.go`, new `pkg/pluginapi/pluginapitest/` | Declares every type and optional interface in 4.2. The Slack plugin gets no-op or pass-through implementations. `pluginapitest` holds the fake `FactReader` and the in-memory `FactStore` with their fixtures. | Frozen; a PR needing a change sends it as a tiny PR to `main` first. |
| `internal/core/runtime.go` | One call site for the optional `pluginapi.CapturePacer` ◆ (no pacer: today's interval). | Frozen; PR 1b implements the pacer in the plugin (`slack/pacing.go`). |
| Harness | `tasks.go` registration split into `tasks_<area>.go`; banned-word list updated: "workflow"/"trigger" are allowed on a page once its PR adds it to `rebuiltPages` (the new list and the one exception from section 2 then apply); until then a simple page may show "Workflow" only as the navigation's link. `architecture_test.go` removed-pages list updated, and the old addresses `/rules`, `/logs`, `/search` may be written only by the redirect. | Each PR adds tasks only in its own file. |
| Docs | — | README, AGENTS.md, `docs/*.md`, screenshots: PR 9 only. |

### 4.2 Shared contracts (declared in PR 0, frozen)

These are what let the parallel PRs meet without editing each other's files. Each has one implementer and any number of users.

**Setup contract** (PR 5 builds the screen; PR 1 fills the report; PR 9 reuses the update panel)

- `pluginapi.CredentialSlot{Key, Label, Why, LinkURL string; Optional bool}`: the three token fields, in Slack's order, from the plugin. PR 5 implements.
- `POST /setup/paste` → `{slot, moved_from, identity, problem}`: which field the pasted token belongs to and who it is. PR 5. Frozen `app.go` routes it, for the setup open in the session, to `setupPaste(w, r, z, plugin)` in `web/paste.go` (answers 501 until PR 5 builds it); with no setup open it redirects to `/setup/`.
- `pluginapi.CapabilityReporter.Capabilities(ctx, Workspace, Env) []Capability` and the partial `{{template "capabilities" .Capabilities}}`. PR 1 implements both; PR 5 and PR 8 only include the partial. It is computed from the stored facts (below) and never calls Slack. Until PR 1 merges the plugin returns nothing and the partial renders nothing.
- `pluginapi.AppUpdater.AppUpdate(ctx, Workspace, Env, want []string) AppUpdate{Lines []string; FullManifest, EditURL, InstallURL string}` with `want` ∈ `plan`, `steps`; `POST /api/app-update/check` → `{done bool, sentence string, retoken []string}`; partial `{{template "app-update" .Update}}`. PR 5 implements (new `slack/app_update.go`); Settings (PR 8) and the Builder card (PR 9) only include the partial and pass `want`.

**Workflow-editor contract** (PR 2 builds it; the new Workflow screen and setup screen 2 both use it)

- `{{template "workflow-editor" .Editor}}` with `workflowEditorView{Mode string /* "page" or "setup" */; Consent bool; Legacy []string; Sentence sentenceView; …today's form values}`.
- The form posts the field names fixed in `workflow_form.go` (today's names, unchanged) to the one write path, `applyRule(ctx, workspaceID, form) (notice, problem, field string)`. Setup screen 2 calls the same function; there is no second parser.
- Who may be chosen is validated against `directory().People` (the `WorkspaceFacts` below), whatever each entry's `Kind`. PR 2 never needs to know about bots; PR 3 only makes the directory contain them.

**Picker contract** (PR 3 builds both pickers; PR 2 and PR 5 only place them)

- `{{template "emoji-picker" (dict "Name" "trigger" "Value" .Trigger "Exclude" .Others "Workspace" .ID)}}` renders a button plus a hidden input called `Name` holding the emoji's short name. `Exclude` is the list that must differ (#94).
- `{{template "people-picker" (dict "Name" "owners" "Values" .Owners "Workspace" .ID)}}` renders hidden inputs called `Name`, one per chosen id.
- Data, from the local snapshot only: `GET /api/emoji?workspace=` → `[{name, glyph, image, group, keywords}]`; `GET /api/people?workspace=&kind=person|bot` → `[{id, label, kind, badge}]`. `pluginapi.Person.Kind` is `person` or `bot`. Both handlers (PR 3's `picker_api.go`) call `requestDirectory(r, workspace)` and nothing else (it is `directory()` for a saved workspace); "Refresh list" posts to `POST /api/facts/refresh?workspace=&kind=`, which calls `FactReader.Refresh`.
- **Before the workspace is saved** (setup screens 1 and 2): the page passes `"Workspace" "~setup"` (`setupWorkspace`) instead of an id. `requestDirectory` and `POST /api/facts/refresh` then read the workspace being connected in the visitor's own session, with the tokens pasted so far, through the same `FactReader`; a setup handler that already holds the setup calls `setupDirectory(ctx, z)`. Both are empty until a token is pasted, are read again when a token is pasted again, and are forgotten when the setup finishes, expires or is signed out of. Their facts are kept under an id of the form `~setup:<random>`, which is never a saved workspace's id. Signatures frozen in PR 0 (`web/directory.go`), bodies PR 1; PR 2, PR 3 and PR 5 only call them.
- Both raise the DOM event `ck:pick` with `{name, value, label}` so the editor can redraw its sentence without knowing the picker's inside.

**Snapshot and budget contract** (PR 0 declares all of it, with a working pass-through and a fake; PR 1 builds the refresher; PR 1b the disposable snapshot cache, the budget and the pacer)

"Snapshot" in this document is the locally stored copy of what Slack told us about a workspace. In code it is called *facts*, because `pluginapi.Snapshot` already means a saved thread.

```go
// pkg/pluginapi/facts.go (PR 0, frozen)
type FactKind string // identity, plan, admin, people, channels, emoji, health: the rows of the table in 1.2

// What is stored. One record per (workspace, kind).
type FactRecord struct {
    Workspace string
    Kind      FactKind
    Version   int             // the plugin's encoding of Data; a record with another version is ignored
    Data      json.RawMessage // raw platform answer, private to the plugin; never a token
    FetchedAt time.Time
    Problem   string          // last refresh error in words; Data keeps the last good value
}

// Where it is stored. The host owns it and hands it to the plugin in Env.Facts.
type FactStore interface {
    Get(workspace string, kind FactKind) (FactRecord, bool)
    Put(FactRecord) error
    Forget(workspace string) error // workspace removed, or its token replaced
}

// What pages read. Built from the records on every call; no field is fetched on demand.
type WorkspaceFacts struct {
    People       []Person                // Kind person|bot
    Channels     []Choice
    Emoji        []Emoji
    Plan         Plan                    // State free|paid|unknown, Name
    Capabilities []Capability
    Rate         RateState
    FetchedAt    map[FactKind]time.Time  // zero: never read yet
    Problems     map[FactKind]string
}
type RateState struct {
    Until        time.Time     // Slack asked us to wait until then; zero: not waiting
    Method       string
    CaptureEvery time.Duration // the polling interval in use; zero: the configured one
    CaptureWhy   string        // why it was stretched, in words from the plugin
}

// The only way the host reads or refreshes. Implemented by the plugin.
type FactReader interface {
    // Never calls the platform. Answers from the store however old the records are, and at
    // most asks the plugin's refresher to refresh what is past its "kept for" time.
    Facts(ctx context.Context, ws Workspace, env Env) WorkspaceFacts
    // A person asked (Refresh list, Check again, a token paste, the update panel). Runs now,
    // ahead of background work, joins a refresh already running, returns when the record is written.
    Refresh(ctx context.Context, ws Workspace, env Env, kind FactKind) error
}

type CapturePacer interface {
    // Asked by core/runtime.go before each polling round. reason is "" when the interval is base.
    NextCapture(ws Workspace, channels int, base time.Duration) (interval time.Duration, reason string)
}
```

```go
// internal/plugins/slack/gate.go (PR 0, frozen)
type priority int // prioUser > prioCapture > prioBackground
type callGate interface {
    Wait(ctx context.Context, method string, p priority) error // blocks until this call may be sent
    Observe(method string, retryAfter time.Duration)           // a 429 was seen
}
```

| Part | Lives in | Written by | Read by |
|---|---|---|---|
| `FactRecord`s | the `FactStore` in `Env.Facts`: in memory (PR 0, `pluginapitest.MemFacts`, also the production default until PR 1b); independently versioned disposable `state/snapshots.json` from `web/snapshot_store.go`, with no app.db migration (PR 1b) | **only** the Slack plugin's refresher, `slack/snapshot.go` (PR 1): single-flight per (workspace, kind), "kept for" times of 1.2, early refresh on the listed events. `Forget` is called by `forgetDirectory` (PR 1). | **only** `slack/snapshot.go` (`Facts`) and `slack/capabilities.go`. No other file, in the plugin or the host, touches the store. |
| `WorkspaceFacts` | built per call by `Facts` from the records, through `memberChoice` and the emoji table | — | the host, through one function: `directory(ctx, workspaceID) pluginapi.WorkspaceFacts` in `web/directory.go` (signature frozen in PR 0, body PR 1), and before saving through `setupDirectory(ctx, z)` / `requestDirectory(r, workspaceID)` beside it (Picker contract). Callers: Home and the check panel (PR 1), `applyRule` and the editor (PR 2), `picker_api.go` (PR 3), the Connect screen (PR 5), Settings (PR 8), the Builder card (PR 9). |
| Refresh on request | `FactReader.Refresh` | — | `POST /api/facts/refresh` (route and handler in PR 0, in frozen `app.go`), `/setup/paste` and `/api/app-update/check` (PR 5), "Check again" (PR 1) |
| Slow-down state (`Rate.Until`, `Method`) | the cooldown in `slack/web.go` | `web.go` on a 429 (PR 1) | `Facts` copies it into `WorkspaceFacts.Rate`; `partials/notice.html` (PR 1) shows it |
| Budget | `slack/budget.go`, behind `callGate`; one gate per workspace token, created by `newGate()` in frozen `plugin.go` | PR 1b: per-method counters at half the published minimum; `Observe` shortens them after a 429 | the one send function in `web.go`, through the seam PR 0 adds. Priority comes from the caller's context: `Refresh` marks `prioUser`, the capture worker `prioCapture`, the refresher's own timers `prioBackground`. |
| Capture pacing (`Rate.CaptureEvery`, `CaptureWhy`) | `slack/pacing.go` | PR 1b's `NextCapture` | `core/runtime.go` (interval) and `Facts` (the sentence on Home; PR 1 already renders it, tested with the fake, and it stays empty until PR 1b fills it) |

What each PR runs against before the others merge:

- **In tests:** `pluginapitest.FakeFacts` (a `FactReader` with settable `WorkspaceFacts`, a call log, and fixtures: 450 members with 3 bots, 250 channels, 2,000 custom emoji, plan `free`/`paid`/`unknown`, a waiting `RateState`) and `pluginapitest.MemFacts`. PR 2, 3, 5 and 8 test only against these; none imports a file of PR 1.
- **In the running program:** PR 0's `slack/snapshot.go` answers `Facts` from today's directory code. So a picker or the Connect screen built before PR 1 merges shows real data with today's call pattern, and gets the snapshot behaviour the moment PR 1 lands, with no change on its side.
- "Reads only the snapshot" is asserted twice: in PR 3, 5 and 8 against the fake (their handlers make `Facts` calls only, and `Refresh` only from a button); end to end with call counts against the fake Slack server in PR 1 and again in PR 9's release gate.

**Other declarations:** `pluginapi.Capability{Key, State, Why, FixLabel, FixURL}`; `Plan{State, Name}`; `Emoji{Name, Glyph, Image, Group string; Keywords []string}`; `Avatar` in the saved-thread contract.

### 4.3 The PRs

| PR | Title | Issues | Owns (only these files) | Needs |
|---|---|---|---|---|
| 0 | Scaffold: file moves, split templates/CSS, routes, nav, contracts, scope | #90, #96 (rename only) | everything in 4.1 and 4.2 | #80 merged; G1 for the scope line |
| 1 | Snapshot (stage A), capability report, slow-down notice, Home | #93, #87 (notices), #80 fold-in | `slack/{web, snapshot, capabilities, health, directory, delete_access, socket_check, live_failure}.go`, `web/{directory, dashboard, check, problems}.go`, `pages/home.html`, `partials/{capabilities, unavailable, notice}.html` | 0 |
| 1b | Snapshot persistence, budgets, capture pacing (stage B) | #93 | `slack/{budget, pacing}.go`, `web/snapshot_store.go` (independently versioned disposable cache; no app.db migration) | 0 to build; **1 merged** before it merges |
| 2 | Workflow page: summary + trigger → steps editor, status emoji | #96, #94 | `web/{workflow, workflow_apply, setup_workflow}.go`, `pages/{workflow, setup_workflow}.html`, `partials/workflow_editor.html`, `static/rules.js` → `workflow.js`, `css/workflow.css` | 0 |
| 3 | Pickers: Slack-like emoji picker; people **and** apps & bots | #92, #91 | `static/picker.js`, `partials/{emoji_picker, people_picker}.html`, `css/picker.css`, `slack/emoji.go`, `slack/emoji/`, `slack/people.go`, new `web/picker_api.go` | 0 |
| 4 | Keep a waiting delete when the new workflow still deletes it | #95 (+ safety of #91) | `web/{delete_safety, delete_carry, builtin_reconcile, builtin_match, recent, scheduled}.go`, `partials/recent.html`, `migrations/012-delete-carry.sql` | 0 |
| 5 | Connect screen: three token fields, deep links, update-the-app panel | #82, #84, #88 | `web/{setup_connect, setup_try, paste, connect}.go`, `static/{paste, wizard}.js`, `pages/{setup_connect, setup_try}.html`, `partials/app_update.html`, `css/setup.css`, `slack/{setup, app_links, app_update (new), cleanup_guide, simple_setup, guide, connect}.go`, `slack/help/` | 0 |
| 6 | Saved threads: Slack-like viewer, avatars, search | #97 | `web/viewer.go`, `pages/threads.html`, `css/threads.css`, `slack/{content, written, avatars}.go`, `internal/storage` | 0 |
| 7 | Activity page | #98 | `web/{logs, workspace_view}.go`, `pages/activity.html`, `css/activity.css` | 0 |
| 8 | Settings: sections, folder picker, desktop password removed, plugins hidden | #99, #89, #85, #86, #87 (section removed) | `web/{settings, advanced_settings, archive_move, auth, desktop}.go`, new `web/folder_picker.go` + `folder_picker_darwin.go`, `pages/settings.html`, `css/settings.css`, `desktop/macos/` only if the fallback is needed | 0 |
| 9 | Workflow Builder card, docs, release gate | #83, #80 follow-ups, #100 close-out | `web/builder_settings.go`, `partials/builder.html`, `slack/{workflow, workflow_confirm}.go`, `README.md`, `AGENTS.md`, `docs/*`, `docs/screenshots/`, `release.yml` | **1–8 and 1b, all merged** |

**Build graph (final).**

```
#80 merged ─► PR 0 ─┬─► PR 1 ──────────┐
   (+ G1)           ├─► PR 1b ─(merges after PR 1)─┤
                    ├─► PR 2 ──────────┤
                    ├─► PR 3 ──────────┤
                    ├─► PR 4 ──────────┼─► PR 9 ─► release
                    ├─► PR 5 ──────────┤
                    ├─► PR 6 ──────────┤
                    ├─► PR 7 ──────────┤
                    └─► PR 8 ──────────┘
```

- **Nine PRs start the moment PR 0 is on `main`** (1, 1b, 2–8). Each compiles, runs and passes its own acceptance on `main` + itself: every type, route, partial name, stub file and fake it needs from another PR is in PR 0.
- **No build edge between PR 1–8.** In particular PR 3 (pickers), PR 2 (editor), PR 5 (Connect) and PR 8 (Settings) read workspace data through `directory()`/`FactReader` and test against `pluginapitest.FakeFacts`; none waits for PR 1's refresher.
- **One merge edge: PR 1 → PR 1b.** PR 1b owns different files and is written at the same time, but its acceptance (restart inside the "kept for" time, budgets, pacing) measures PR 1's refresher, so it is rebased and accepted once PR 1 is on `main`. Stage B's history budget also takes its number from G2, which PR 1 runs.
- **PR 9 needs everything.**

No file appears in two rows. PR 1–8 may merge in any order; when several are ready at once the suggested order is 1, 4, 3, 2, 5, 6, 7, 8, then 1b. PR 9 starts only when all of them are on `main`: its card includes PR 5's update panel and PR 1's capabilities, its documentation and screenshots describe every page, and its release gate runs every task. Any PR touching a frozen file, or a file owned by another row, fails review.

### 4.4 Acceptance per PR

All PRs: `go test ./...`, `internal/architecture` green (no platform word outside `internal/plugins/`; new copy with "Slack" comes from the plugin), usability harness `-fake` green for existing T1–T9, no banned word on the pages it touches. New harness tasks (agent reads only the screen):

| PR | Done when | Harness tasks |
|---|---|---|
| 0 | `FactReader` pass-through returns the same people, channels and emoji as today's directory (golden comparison on the fake Slack server); `openGate` and the default pacer change no call and no interval; `pluginapitest` fakes compile against the frozen interfaces and are used by one sample test per contract. No visible change except nav labels and URLs; old URLs redirect; every existing test passes unchanged; templates render identically (golden HTML diff limited to nav); the function-body comparison shows differences only in ◆ rows. **Live gate G1** passed, or the scope line is left out (4.5). | T1–T9 pass with the new nav. |
| 1 | **Stage A**, against the fake Slack server with a fake clock and a workspace of 450 members (3 pages), 250 channels (2 pages for each of the two channel methods) and custom emoji. *Page polls:* Home + Workflow open in two tabs for 10 minutes cause **0** direct calls, and the totals below are the **same with 1 tab and with 10**. *Refreshes in those 10 minutes, counted as full reads, not calls:* members ≤ 1 (kept 1 h; 3 calls), emoji ≤ 1 (kept 1 h; 1 call), channels ≤ 3 (kept 5 min: at 0, 5 and 10 min; 4 calls each). *No page open:* after the first read, 0 list calls for 10 minutes. *Single-flight:* 20 simultaneous page loads on a cold start cause one read per kind. A forced 429 shows the slow-down line with a resume time and clears itself. Plan `free`/`std`/`missing_scope` fixtures each produce the right sentences. **Live gate G2** (history tier on a new app). **Live:** on a Free workspace `team.billing.info` answers `free` and the steps card shows the reason. | T10 "Why can't I use Workflow Builder steps?" answered from the screen ≤ 10 s. T11 "ChatKeeper stopped for a moment; why, and when does it continue?" |
| 1b | **Stage B.** Restart inside the "kept for" time → 0 list calls; restart after it → one read per expired kind. Budget: a scripted burst of user actions plus background refreshes never sends more than half the published minimum of any method in any minute (≤ 10/min for Tier 2, ≤ 25/min for Tier 3), and a user action is never queued behind a background refresh. Pacing: a 40-channel polling fixture stays ≤ 25 `conversations.history` calls/min and Home says the interval was stretched and why. Cache works beside an rc.11 database without migrating app.db and is harmless to roll back (file ignored by stage A); unreadable or newer cache files are deleted and rebuilt. | T11 repeated after a restart. |
| 2 | Summary sentence always equals the saved config; each step switch round-trips to YAML; status emoji saved and used on the next run; trigger emoji refused as status emoji; consent shown when Delete goes off → on; legacy configs still render read-only; setup screen 2 and the new Workflow screen post to the same `applyRule`. | T2, T3 (existing) on the new page. T12 "Use 👀 instead of ⏳ while a thread waits" ≤ 5 clicks. |
| 3 | Search "cab" finds 🗄️; custom emoji listed; keyboard only works; picker opens < 100 ms with 2,000 custom emoji; a bot reacting triggers save, and delete only when chosen; bot warning shown; ChatKeeper's own bot is not listed and is refused on save (R24); pickers read only the snapshot: against `FakeFacts` the two endpoints make `Facts` calls only, and `Refresh` only from "Refresh list" (the end-to-end count of 0 Slack calls on open is PR 1's and PR 9's). **Live gate G4:** a bot-added reaction carries the bot's user id. | T6 (existing). T13 "Let the bot named Deploy Bot delete by reacting" ≤ 6 clicks and can state the consequence. T14 "Change the emoji to the recycling symbol" by search, 0 scrolling. |
| 4 | Every row R1–R41 of section 3 passes, each also with a restart in the middle, each asserting "deleted exactly once" or "kept with this exact reason". Carry writes are one transaction (a fault injected after each statement leaves the old or the new state, never a mix). No test shows a channel armed by a carry. A property test over random sequences of up to five rule changes and reaction removals asserts the two invariants: `authorizers` never grows, and a thread is deleted only if some reaction approves under its `origin_rule`, every rule in between and the current one. Migration `012` applies on an rc.11 database. Gate 8 unchanged. | T15 "Add #other to the channels while a thread is waiting; what happens to it?" → it is deleted; row never shows "the rule changed". |
| 5 | Token in the wrong field moves; three at once fill all; each field answers within 3 s; deep links carry the app id after the first token; capability block appears before Continue; zero banned words; non-admin and no-user-token sentences shown. **Update panel:** a `missing_scope` fixture shows exactly the one line to add and nothing else; Check again gives each of its three answers from three fixtures (scope now present; still missing; token refused → re-paste); the strings "one click" and "tokens stay the same" appear nowhere. **Live gate G3:** the `oauth`, `app-manifest` and `install-on-team` links open the right page. | T1 budget (≤ 3 min, ≤ 15 clicks, 2 pastes, 0 typed). T9 (member). T16 "Where do I get the third token?" → opens the right Slack page in 1 click. T22 "ChatKeeper says it can't see your Slack plan. Fix it." using only the panel and the fake Slack app pages. |
| 6 | Golden renders for the corpus fixtures (formatting, bot badge, reactions, replies, files, edited, deleted banner); avatars served from disk, no request leaves the machine (CSP test); old saves show initials; search highlights. | T8 (existing). T17 "Who replied second in the deploy thread, and with which reaction?" from the viewer alone. |
| 7 | A full run reads as ≤ 6 plain lines; Problems only filter; every problem has a fix button; raw ids only inside Technical log; download still redacts tokens. | T18 "Why was 'Q3 numbers' not deleted?" ≤ 2 clicks. T7 (existing, three faults). |
| 8 | Desktop: no password form, route 404, no Sign out. Server: password change e2e. Folder: dialog result or in-page browser → validated → move → old folder kept; cancel changes nothing; unwritable folder refused in words. Plugins list absent with one plugin, present with a second test plugin. **Live gate G6 (Mac):** dialog comes to the front. | T19 "Move saved threads to the folder Backups on the Desktop" 0 typed characters. T20 "Replace the Bot token" ≤ 3 clicks to the right Slack page. |
| 9 | Card is ≤ 8 lines in every state. Fixtures: Free → Not available; paid without token → Needs the App-Level Token; paid + token → **Add the steps, never Ready**; panel finished → Almost ready; first `function_executed` → Ready; changed step list → back to Add the steps with only the changed lines; downgrade → Not available. Message-link failure shows the new sentence in Slack and on the card. README/AGENTS/screenshots match the new names. **Live gate G5** on a paid workspace. **Stage C:** 30-minute live soak, two tabs open, polling mode, no 429. **Release gate:** T1–T20 and T22 `-live -strict` on a Free **and** a paid workspace; **T21 on the paid workspace only, and it must pass for the release to be tagged.** | T21 "Use ChatKeeper inside a Slack workflow" (paid): from the card, through the update panel, to a first step run and the card showing Ready. |

### 4.5 Live gates and risks

| Gate | PR | What must be seen on a real workspace | If it fails |
|---|---|---|---|
| G1 | 0 | A manifest-created app with `team.billing:read` installs on a Free and on a paid workspace and `team.billing.info` answers with the bot token. | Try the user token. If neither works, leave the scope out: plan stays `unknown`, the Builder card relies on the token, the update panel and the first event only, the Free sentence drops "Your workspace is on Free", and `old_history` uses `is_limited` alone. |
| G2 | 1 | New app: `conversations.history` returns > 15 messages for `limit=200`; 10 calls in a minute are accepted. | Stage B budgets history at 1/min with pages of 15, the polling interval is stretched with a visible reason, and the App-Level Token is recommended on Home. |
| G3 | 5 | `app-settings/<team>/<app>/{oauth, app-manifest, install-on-team}` open the right pages. | That link opens the generic app list and the words name the page to click. |
| G4 | 3 | A reaction added by a bot arrives with the bot's user id. | The Apps & bots tab is not shipped; #91 is answered with the reason. |
| G5 | 9 | Paid workspace: update panel → Save Changes → Reinstall → the ChatKeeper steps appear in Workflow Builder → first `function_executed` arrives → card says Ready. Also recorded: whether Slack demanded a reinstall, whether the token strings changed, and what a Free workspace does with the steps manifest. | The card's wording and the docs follow what was seen; if no event arrives the card stays "Almost ready" and the release is not tagged with T21 failing. |
| G6 | 8 | foreground: verified in the owner's Mac test of the next release candidate; cancel and spaces/non-ASCII paths: unit tested. | The `chatkeeper://pick-folder` fallback in 1.3. |

- **Existing installs and the new scope:** they see plan "unknown" until they finish the update panel (add the line, save, reinstall, and re-paste tokens if Slack issues new ones). Nothing is blocked meanwhile.
- **Parallel UI drift:** wording is fixed by this file; PR 9 does a single pass over all pages against section 2.
- **PR 0 is larger than a typical scaffold:** it is mechanical, checked by the function-body comparison, and nothing else starts until it is merged.

## 5. Owner decisions: adopted defaults

The owner was asked on 2026-11-30; these are **adopted as defaults** so work is not blocked. Each can be overridden by the owner at any time; the cost of changing later is stated.

| # | Decision | Adopted default | If overridden |
|---|---|---|---|
| 1 | Read the Slack plan | **Add bot scope `team.billing:read`** (subject to G1). Existing apps: update the app, then reinstall (1.1). | Drop the line from `manifest.go`; behaviour is G1's fallback. One file. |
| 2 | Desktop admin password | **Removed on the desktop app; the server keeps it** (under Settings > Advanced, with an end-to-end test). | Keep the form in desktop mode: PR 8 only. |
| 3 | Bots chosen in Who | **May delete**, not only save, with the warning shown and the safety rules of section 3. | Save-only bots: PR 3 hides the warning and PR 2's write path keeps bots out of the delete-approval list; R1–R3 and R24 still hold. |
| 4 | Navigation names | **"Saved threads" and "Activity"** (instead of Search and Logs). | Two labels in `layout.html` and the harness word list. |
