# ChatKeeper v2: for non-technical users

Design for epic #100 (owner feedback on v0.1.0-rc.11: #80, #82–#99). Read against `main` at 69ba2c8. It builds on [simple-setup.md](simple-setup.md); where the two differ, this file wins.

**The product in one sentence:** react to a thread, ChatKeeper saves it and (if you want) deletes it from Slack. It is the workflow a Free-plan workspace cannot build in Slack.

**Three rules for every screen**

1. **One thing to do.** Each screen has one primary action; everything else is collapsed.
2. **No half-working features.** A control either works end to end in this mode or is not shown.
3. **Always say why.** A feature that is unavailable is shown greyed with one sentence and one fix: *"Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow below does the same job."* Never a silent failure, never a hidden option the user was told about elsewhere.

---

## 1. Research

Slack facts were checked on 2026-11-30 against `docs.slack.dev` and `slack.com/help`. **Certain** = stated on the cited page. **Inferred** = reasoning; needs the live check named in the PR plan.

### 1.1 Which API tells us the plan and what will work

| Question | Answer | Status |
|---|---|---|
| Plan of the workspace | `team.billing.info` → `{"ok":true,"plan":"free"}`. Values `free`, `std` (Pro), `plus` (Business+), `enterprise`, `compliance`. Scope `team.billing:read`, bot or user token, Tier 3. | Certain ([method page](https://docs.slack.dev/reference/methods/team.billing.info)) |
| Other methods | `team.info`, `auth.test`, `team.billableInfo`, `apps.connections.open` return **no** plan. `team.accessLogs` answers `paid_only` on Free but needs the broad `admin` user scope. | Certain; we do not use the probe |
| Workflow Builder on Free | "Available on paid plans"; after a downgrade existing workflows stop. | Certain ([help](https://slack.com/help/articles/360035692513-Guide-to-Slack-Workflow-Builder), [Free limits](https://slack.com/help/articles/27204752526611-Feature-limitations-on-the-free-version-of-Slack)) |
| Custom steps on Free | "You cannot develop custom workflow steps using a Free plan." | Certain ([workflow steps](https://docs.slack.dev/workflows/workflow-steps)) |
| Does a Free workspace accept a manifest that contains `functions`? | Not documented. It does not matter for setup: the default manifest has no steps; they are added later from the Workflow Builder card, which Free never offers. | Unknown; live check in PR 1 only decides the wording |
| Is there an API that says "steps are usable"? | None found. We derive it: `plan != free` **and** app token present **and** live connection open. | Inferred |
| Free history limit | Free shows the most recent 90 days; `conversations.history` returns `is_limited` when older messages exist. | Certain (limit, field); inferred that replies behave the same |
| Who can delete other people's messages | Only workspace owners/admins (and owners can restrict further). `users.info` gives `is_admin`/`is_owner`. A bot token deletes only the bot's posts. | Certain ([chat.delete](https://docs.slack.dev/reference/methods/chat.delete)) |
| Bots in the people list | `users.list` objects carry `is_bot`/`is_app_user`. A bot's reaction arrives as `reaction_added` with `user` = the bot's user id. | Fields certain; that the list includes bots and the event carries the bot id is inferred, but rc.11 already filters bots out of this list in `person()`, so they are there |
| App id from tokens | `auth.test` → `bot_id` → `bots.info` → `app_id` (already done in `botApp`). | Certain |
| Deep links | `api.slack.com/apps?new_app=1&manifest_yaml=…` is documented. Per-app pages are not documented; the repo's live-tested form is `app.slack.com/app-settings/<team id>/<app id>/<page>` (`AppSettingsURL`; the older `api.slack.com/apps/<app id>/<page>` named in #88 no longer resolves). Pages used: `oauth`, `general`, `socket-mode`. | Create link certain; per-app form from our own live test; `oauth` page needs the PR 5 live check |

**Earliest possible detection.** Before the app is installed ChatKeeper holds no token, so nothing can be asked. The earliest moment is the instant the Bot User OAuth Token lands in the Connect screen. At that moment, in one burst (5 calls): `auth.test`, `bots.info`, `team.info`, `team.billing.info`, and with the user token `users.info` on its owner. The result is a **capability report** stored per workspace and shown on the same screen before the user continues.

**The one manifest change:** add bot scope `team.billing:read`. Existing installs lack it; `missing_scope` is treated as plan *unknown* (nothing is blocked) with a quiet line: "ChatKeeper can't see your Slack plan yet. **Reinstall the app ↗** (one click in Slack, tokens stay the same)."

**Capability report** (plugin → host through `pluginapi.Capability{Key, State, Why, FixLabel, FixURL}`; state is `ok`, `limited`, `unavailable`, `unknown`):

| Key | Unavailable / limited when | Sentence shown |
|---|---|---|
| `save` | bot token rejected | "Slack no longer accepts ChatKeeper's token." · Paste a new token |
| `delete_all` | no user token | "ChatKeeper can save threads but can't delete them: the User OAuth Token is missing." · Paste it |
| `delete_all` (limited) | user is not admin/owner | "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages. Threads with other people's messages are saved and stay in Slack." · Ask an admin |
| `instant` | no app-level token, or connection refused | "ChatKeeper checks every 2 minutes. Add the App-Level Token to make it instant." · Add it |
| `builder_steps` | plan is `free` | "Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job." |
| `builder_steps` | paid, no app-level token | "Workflow Builder steps need the App-Level Token." · Add it (#80) |
| `old_history` (limited) | plan is `free` or `is_limited` seen | "Slack's Free plan hides messages older than 90 days. ChatKeeper can only save what Slack still shows." |
| `plan` (unknown) | `missing_scope` | reinstall line above |

### 1.2 Rate limits and caching

Limits are per method, per workspace, per app; over the limit Slack answers HTTP 429 with `Retry-After` seconds ([rate limits](https://docs.slack.dev/apis/web-api/rate-limits)). Tiers: T1 1/min, T2 20/min, T3 50/min, T4 100/min. The 2025 cut to 1 request/min for `conversations.history`/`replies` applies to commercially distributed apps; "internal customer-built applications are not impacted" (certain). A manifest app created inside the user's own workspace is internal (inferred, consistent with rc.11 behaviour).

**What went wrong in rc.11:** open pages call Slack. Home polls every 5 s and probes every 10 s; the Workflow page re-runs its whole handler every 5 s and refetches the directory every minute (`users.list` all pages, `conversations.list` twice, `emoji.list` twice); wizard step 2 has no cache at all. `users.list`, `conversations.list` and `emoji.list` are Tier 2, so two open tabs are enough to hit 429.

**Rule: a page view or page poll never calls Slack.** Pages read a local snapshot; only the background worker, a user action (Save, Refresh, paste) or expiry refreshes it.

| Data | Methods (tier) | Kept for | Refreshed early by |
|---|---|---|---|
| Identity, app id | `auth.test` (special), `bots.info` (T3) | 10 min / until the token changes | token paste, a 401-class error |
| Plan, team name | `team.billing.info`, `team.info` (T3) | 6 h | "Check again", reinstall |
| Admin level | `users.info` (T4) | 10 min | "Check again" |
| People and bots | `users.list` (T2) | 1 h | "Refresh list" in the picker; unknown id → one `users.info` |
| Channels | `users.conversations` (T3), `conversations.list` (T2) | 5 min | joining a channel, `channel_*`/`member_joined_channel` events, "Refresh list" |
| Custom emoji | `emoji.list` (T2) | 1 h | `emoji_changed` event, "Refresh list" |
| Health | `conversations.info` (T3) | 2 min | Check now |
| Thread capture | `conversations.history`/`replies` (T3), `files.info` (T4) | not cached | — |
| Writes | `reactions.add` (T3), `reactions.remove` (T2), `chat.delete` (T3), `chat.postMessage` (special, ~1/s per channel) | — | — |

Implementation (all in `internal/plugins/slack`): one `snapshot` store keyed by (workspace, kind) persisted in SQLite so a restart does not refetch; single-flight per key; stale-while-revalidate (serve the old value, refresh in the background); a per-method budget at half the tier so user actions always have headroom; polling capture spaces `conversations.history` calls so that channels × calls stays under 25/min and stretches the interval (and says so) when there are too many channels. The existing per-token cooldown in `web.go` stays and now publishes its state.

**When Slack does rate-limit us**, Home and Activity show one calm line, never an error page:

> ⏸ Slack asked ChatKeeper to slow down. It will continue at 3:42 PM (in 40 seconds). Nothing is lost; marked threads are saved as soon as it resumes.

If it happens more than 3 times in 10 minutes the line adds: "This usually means ChatKeeper watches many channels without the App-Level Token. **Make it instant**". Activity records each pause with the method in the technical detail.

### 1.3 Folder picker

A browser cannot hand a web page the absolute path of a folder, and the Mac app is a menu-bar app that opens the system browser (no embedded webview), so the picker has to be opened by a local process.

- **Mac app (desktop mode):** the page posts to `POST /api/desktop/pick-folder` (session + CSRF, desktop mode only). The server runs the system "choose folder" dialog (`osascript -e 'POSIX path of (choose folder with prompt "Where should ChatKeeper keep saved threads?" default location …)'`), waits, and returns the path or "cancelled". No new entitlement, no Swift change. **Inferred to work; live check in PR 8** (dialog comes to the front; cancel; a path with spaces and non-ASCII). **Fallback if the dialog opens behind the browser:** the page opens `chatkeeper://pick-folder?nonce=…`, the Swift app shows `NSOpenPanel` and posts the result to the same endpoint with its bearer token.
- **Server mode / Linux / Windows:** an in-page folder browser backed by `GET /api/folders?path=` (admin session; lists sub-folders only, never files; starts at the data folder; "New folder" button). The typed path remains available behind "Type a path instead".
- **Both:** before moving, the server checks the folder exists or can be created, is writable, is not inside the current archive, and has enough free space, and says the result in words: "✓ 2.1 GB free, 340 MB needed". The move itself is the existing copy-verify-switch in `archive_move.go`.

---

## 2. Information architecture

**Navigation:** `Home · Workflow · Saved threads · Activity · Settings` (+ `Sign out` in server mode only; the Mac app has no accounts, so the link is not shown).

| Page | URL | Replaces | Purpose |
|---|---|---|---|
| Home | `/` | Home | Is it working? What just happened? What needs me? |
| Setup | `/setup/…` | 3-screen wizard | Connect Slack → Your workflow → Try it |
| Workflow | `/workflow` (`/rules` redirects) | Rules | The sentence, and the trigger → steps editor |
| Saved threads | `/threads` (`/view`, `/search` redirect) | Search + viewer | Browse, search, read threads the way Slack shows them |
| Activity | `/activity` (`/logs` redirects) | Logs | What ChatKeeper did, in words; technical log one click away |
| Settings | `/settings` | Settings, Integrations, Advanced | Slack connection · Folder · Workflow Builder · Advanced |

Words: "workflow" (not rule), "User OAuth Token / Bot User OAuth Token / App-Level Token" (Slack's exact names; not "your token", "cleanup token", "xapp"), "saved" (not archived), "Activity" (not logs), "folder" (not path/archive). Banned outside Activity's technical view: ids, raw timestamps, scope names, JSON, "Socket Mode", "manifest", "plugin", "polling", "epoch".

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
- "Where is this? ↗" and "Open the token page ↗" are generic (`api.slack.com/apps`) until one token is accepted; then they deep-link to this app's settings (`AppSettingsURL`): the `oauth` page for the two OAuth tokens, the `general` page for the App-Level Token, with the 3-step popover ("Basic Information → App-Level Tokens → Generate, add `connections:write`").
- The plan/capability block appears the moment the Bot token is accepted (1.1). **Continue** needs only the Bot token.
- Removed from this screen: the permission card's scope names (kept behind the collapsed link), all mention of manifest/Socket Mode.

**Screen 2 · Your workflow**: the Workflow page's summary + editor (2.3) with the consent block ("Threads you mark will be deleted from Slack after they are saved. **[Keep this on]** [Save only]"). **Screen 3 · Try it**: unchanged.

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
┌ 1  Save the thread ───────────────────────────────── always on ─────┐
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

- **One fixed workflow, not a builder.** Steps cannot be added, removed or reordered; each optional step has a switch. Order is fixed because safety depends on it (save → verify → delete). This is stated nowhere; it simply has no drag handles.
- **Who** (#91): `You` · `You and these…` · `Anyone`. The list has two tabs, **People** and **Apps & bots** (bots carry an `APP` badge like Slack), with a search box. Choosing a bot shows: "**Deploy Bot** will be able to save *and delete* threads by reacting. Only add apps you control." With `Anyone`, the existing rule holds: everyone's reaction saves; only you and the chosen people/apps delete. Empty tab: "No other people in this workspace yet." / "No apps or bots in this workspace yet."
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

- Unit = one thread run (grouped), newest first, plus system events (started, paused, slowed down, token problem). Filters: workspace (only when there are two), All / Problems only, date, text.
- Every problem has the cause in words and one fix button; the same sentences as Home.
- "Technical log" (collapsed) is today's raw view with level filter; tokens redacted as today.

### 2.6 Settings

```
Settings · Acme

Slack connection                                    ● Connected · Free plan
  User OAuth Token       xoxp-…a1b2   ✓ You (Ana) · admin   [Replace] ↗
  Bot User OAuth Token   xoxb-…c3d4   ✓ ChatKeeper          [Replace] ↗
  App-Level Token        Not added    Makes it instant      [Add]     ↗
  [Check again]   [Reinstall the app in Slack ↗]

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
- **Workflow Builder** (#83), when available, is one card:

```
Slack Workflow Builder                                      ● Ready
  Use ChatKeeper as steps inside your own Slack workflows.
  [● on] Run workflow steps
  Steps you can add in Slack: Archive thread · Save thread file · Delete thread
  [Open Workflow Builder ↗]   [How to add a step (3 pictures) ↗]
  ⚠ Last run failed: the step has no message link. In Slack, edit the step
    → Message link → {} Insert a variable → Link to message.
```

  Inputs/outputs tables, the YAML and the long explanations move to `docs/slack-workflow-steps.md` behind "How to add a step". "Run workflow steps" defaults to **on** when the capability is available. The built-in workflow and builder steps can both be on; a thread already handled by one is not handled twice (existing run de-duplication).

---

## 3. Decisions per issue

| # | Decision |
|---|---|
| #80 | **Being built** on `fix/xapp-missing-hint`; not duplicated. v2 folds its hint into the `instant` and `builder_steps` capabilities and uses the name "App-Level Token". The scaffold PR starts after it merges. Two follow-ups from live testing land in PR 9: steps default on; the message-link error wording above. |
| #82 | **Build.** Same three screens; fewer concepts: Slack's own token names, exact deep links, capability block, no scope names, banned-word list enforced by the harness. We cannot remove the "create app + install" clicks without hosting a shared Slack app (a hosted OAuth service is out of scope for a self-hosted product). |
| #83 | **Build.** One card (2.6); reference moves to docs. |
| #84 | **Build.** Three labelled fields in Slack's order; any field accepts any token (2.2). |
| #85 | **Remove in desktop mode**; keep and test in server mode. |
| #86 | **Build.** Hide plugin list and platform words while one plugin exists; settings file under Advanced. Architecture unchanged. |
| #87 | **Remove the section**; replace with capability notices tied to a fix. |
| #88 | **Build.** Rename to "User OAuth Token", one-line reason, deep link to this app's `oauth` settings page (1.1 explains why the URL differs from the one in the issue). The config key `cleanup_token` stays (no migration); only labels change. |
| #89 | **Build.** Native dialog on the Mac app, in-page folder browser elsewhere, validation before the move (1.3). |
| #90 | **Build.** This document: new nav, Slack's words, one action per screen, the unavailable pattern. Visual polish stays within the existing dark theme and CSS; no framework. |
| #91 | **Build.** Apps & bots tab with an explicit "can delete" warning. Default stays "You". |
| #92 | **Build.** Search, categories, frequently used (local), custom emoji. No skin tones, no GIFs, no "Add emoji". |
| #93 | **Build.** Capability report at token paste; snapshot cache; pages never call Slack; slow-down line with resume time (1.1, 1.2). |
| #94 | **Build.** Two emoji fields in step 3; keys exist, UI only, plus the "must differ" check. |
| #95 | **Build**, see below. |
| #96 | **Build.** Page renamed Workflow, sentence kept, trigger → steps editor with fixed steps (2.3). Not a free-form builder: reordering would let delete run before save. |
| #97 | **Build.** Slack-like viewer; avatars saved at save time, initials for older threads (2.4). |
| #98 | **Build.** Activity page grouped by thread, plain events, filters, fixes; technical log collapsed (2.5). |
| #99 | **Build.** Three sections + Advanced (2.6). |

**#95 in detail.** Today any change to the trigger, approval, channels or capture view starts a new delete epoch and `cancelPendingDeletes` keeps every waiting thread ("the rule changed before it was deleted"). The epoch exists so that reactions older than the rule never delete. A waiting thread is different: a named owner marked it under a valid rule and its timer is running. New behaviour: when the epoch changes, each waiting thread is **re-checked against the new workflow** and carried into the new epoch, with its original deadline, if all hold: Delete is still on; its channel is still watched; the stored reactions still contain the (new) trigger emoji from someone who may delete under the new workflow. The last-moment live re-read before deleting is unchanged, so a removed reaction still cancels. Otherwise it is kept, with a specific reason instead of the generic one:

- "Kept in Slack: Delete was turned off." · "Kept in Slack: #general is no longer watched."
- "Kept in Slack: the workflow now uses 🗑️ and this thread has 🗄️. React with 🗑️ to delete it."
- "Kept in Slack: Ana can no longer delete with a reaction."

A longer or shorter wait applies to new threads; waiting threads keep their deadline (shortening must not surprise anyone watching ⏳). Changing only the status emoji, thread file or folder never touched the epoch and still does not.

---

## 4. PR plan

Ten PRs. PR 0 is small and goes first; PR 1–8 then run **in parallel**, each in its own worktree; PR 9 closes. Built-in workflow work is PR 1–5; integrations come last (PR 9).

### 4.1 Why a scaffold, and the shared-file rules

Today four files would be edited by almost every PR: `templates/admin.html` (35 KB, every page behind `{{if eq .Kind}}`), `static/app.css`, the path switch in `app.go`, and `pkg/pluginapi/api.go`. PR 0 removes that contention without changing behaviour:

| Shared file | PR 0 does | Rule afterwards |
|---|---|---|
| `templates/admin.html` | Split into `templates/layout.html` (nav, shell), `templates/pages/{home,setup,workflow,threads,activity,settings}.html`, `templates/partials/{picker,people,unavailable,notice,recent}.html`. Glob-parsed. | A PR edits only its own page file and the partials it owns. `layout.html` is frozen. |
| `static/app.css` | Keep as base; add empty `static/css/{workflow,threads,activity,settings,setup,picker}.css`, all linked from the layout. | Page styles go in the page file. `app.css` is frozen except PR 0. |
| `app.go` router | New routes `/workflow`, `/threads`, `/activity`, `/api/folders`, `/api/desktop/pick-folder` wired to named handler funcs (stubs call the old handlers); redirects from `/rules`, `/logs`, `/view`, `/search`. `openapi.json` updated once. | No PR touches the switch or `openapi.json`; each fills its handler in its own file. |
| `pkg/pluginapi/api.go` | Declares every new type and optional interface used below: `Capability`, `CapabilityReporter`, `Person.Kind` (`person`/`bot`), `RateState`, `CredentialSlot.{Label,Why,LinkURL}`, `Avatar` in the saved-thread contract. Slack plugin gets no-op implementations. | Frozen; a PR needing a change sends it as a tiny PR to `main` first. |
| `internal/plugins/slack/setup.go` | Manifest gains `team.billing:read`; `scopes_test.go`, `examples/slack-app-manifest.yaml` updated. | Manifest frozen. PR 5 owns the rest of the file. |
| `rules.go` | Renamed `workflow.go`; `directory()` moved out to `internal/web/directory.go`. | PR 2 owns `workflow.go`; PR 1 owns `directory.go`. |
| Harness | `tasks.go` registration split so each area has `tasks_<area>.go`; banned-word list updated ("workflow"/"trigger" now allowed; new list from section 2). `architecture_test.go` removed-pages list updated. | Each PR adds tasks only in its own file. |
| Docs | — | README, AGENTS.md, `docs/*.md`, screenshots: PR 9 only. |

### 4.2 The PRs

| PR | Title | Issues | Owns (only these files) | Needs |
|---|---|---|---|---|
| 0 | Scaffold: split templates/CSS, routes, nav, contracts, scope | #90, #96 (rename only) | everything in 4.1 | #80 merged |
| 1 | Slack snapshot cache, capability report, slow-down notice, Home | #93, #87 (notices), #80 fold-in | `slack/web.go`, new `slack/snapshot.go`, `slack/capabilities.go`, `slack/health.go`, `slack/cleanup_settings.go` (DeleteAccess part), `web/directory.go`, `web/problems.go`, `web/settings.go` (dashboard func only), `pages/home.html`, `partials/{unavailable,notice}.html`, migration `012-snapshots.sql` | 0 |
| 2 | Workflow page: summary + trigger → steps editor, status emoji | #96, #94 | `web/workflow.go`, `web/builtin_workflow.go` (settings write path only), `pages/workflow.html`, `static/rules.js` → `workflow.js`, `css/workflow.css` | 0 |
| 3 | Pickers: Slack-like emoji picker; people **and** apps & bots | #92, #91 | `static/picker.js`, `partials/{picker,people}.html`, `css/picker.css`, `slack/emoji.go`, `slack/emoji/`, `slack/simple_setup.go` (`SetupPeople`), `slack/cleanup_settings.go` (`person()` only) | 0 |
| 4 | Keep a waiting delete when the new workflow still deletes it | #95 | `web/delete_safety.go`, `web/builtin_workflow.go` (`builtinReconcile`, `cancelPendingDeletes`), `web/recent.go`, `web/scheduled.go`, `partials/recent.html` | 0 |
| 5 | Connect screen: three token fields, deep links, capability block | #82, #84, #88 | `web/simple_wizard.go`, `web/paste.go`, `web/connect.go`, `static/{paste,wizard}.js`, `pages/setup.html`, `css/setup.css`, `slack/setup.go` (slots, links), `slack/guide.go`, `slack/help/`, `slack/connect.go` | 0 (shows PR 1's report when present; a stub until then) |
| 6 | Saved threads: Slack-like viewer, avatars, search | #97 | `web/viewer.go`, `templates/view.html` → `pages/threads.html`, `css/threads.css`, `slack/content.go`, `slack/written.go`, avatar download in `slack/plugin.go` save path, `internal/storage` | 0 |
| 7 | Activity page | #98 | `web/logs.go`, `web/workspace_view.go`, `pages/activity.html`, `css/activity.css` | 0 |
| 8 | Settings: sections, folder picker, desktop password removed, plugins hidden | #99, #89, #85, #86, #87 (section removed) | `web/settings.go` (all but dashboard), `web/workflow_settings.go` (Advanced part), `web/archive_move.go`, new `web/folder_picker.go` + `folder_picker_darwin.go`, `web/auth.go`, `web/desktop.go`, `pages/settings.html`, `css/settings.css`, `desktop/macos/` only if the fallback is needed | 0 |
| 9 | Workflow Builder card, docs, release gate | #83, #80 follow-ups, #100 close-out | `web/workflow_settings.go` (Integrations part), `templates/workflow-settings.html` → `partials/builder.html`, `slack/workflow.go`, `slack/workflow_confirm.go`, `README.md`, `AGENTS.md`, `docs/*`, `docs/screenshots/`, `release.yml` | 1, 8 |

Two files are split between PRs by function (`builtin_workflow.go`: PR 2 write path / PR 4 reconcile; `cleanup_settings.go`: PR 1 access / PR 3 `person()`; `settings.go`: PR 1 dashboard / PR 8 the rest; `workflow_settings.go`: PR 8 / PR 9). PR 0 moves those functions into separate files where it is a pure move (`web/dashboard.go`, `web/builder_settings.go`), so in practice no file has two owners. Merge order when several are ready: 1, 4, 3, 2, 5, 6, 7, 8, then 9. Any PR touching a frozen file fails review.

### 4.3 Acceptance per PR

All PRs: `go test ./...`, `internal/architecture` green (no platform word outside `internal/plugins/`; new copy with "Slack" comes from the plugin), usability harness `-fake` green for existing T1–T9, no banned word on the pages it touches. New harness tasks (agent reads only the screen):

| PR | Done when | Harness tasks |
|---|---|---|
| 0 | No visible change except nav labels and URLs; old URLs redirect; every existing test passes; templates render identically (golden HTML diff limited to nav). | T1–T9 pass with the new nav. |
| 1 | Fake Slack server counts calls: 10 minutes with Home + Workflow open in two tabs → **0** Slack calls from page polls; ≤ 1 `users.list`, `conversations.list`, `emoji.list` each. A forced 429 shows the slow-down line with a resume time and clears itself. Plan `free`/`std`/`missing_scope` fixtures each produce the right sentences. **Live:** on a Free workspace `team.billing.info` answers `free` and the steps card shows the reason; note whether Slack accepts the steps manifest there. | T10 "Why can't I use Workflow Builder steps?" answered from the screen ≤ 10 s. T11 "ChatKeeper stopped for a moment; why, and when does it continue?" |
| 2 | Summary sentence always equals the saved config; each step switch round-trips to YAML; status emoji saved and used on the next run; trigger emoji refused as status emoji; consent shown when Delete goes off → on; legacy configs still render read-only. | T2, T3 (existing) on the new page. T12 "Use 👀 instead of ⏳ while a thread waits" ≤ 5 clicks. |
| 3 | Search "cab" finds 🗄️; custom emoji listed; keyboard only works; picker opens < 100 ms with 2,000 custom emoji; a bot reacting triggers save, and delete only when chosen; bot warning shown. **Live:** bot-added reaction carries the bot's id. | T6 (existing). T13 "Let the bot named Deploy Bot delete by reacting" ≤ 6 clicks and can state the consequence. T14 "Change the emoji to the recycling symbol" by search, 0 scrolling. |
| 4 | Table test over every rule change × waiting thread: still matches → deleted at the original deadline, exactly once, across a restart; no longer matches → kept with the specific reason; Delete off → kept; reaction removed → kept. Gate 8 unchanged: a thread marked before the rule and never scheduled is still never deleted. | T15 "Add #other to the channels while a thread is waiting; what happens to it?" → it is deleted; row never shows "the rule changed". |
| 5 | Token in the wrong field moves; three at once fill all; each field answers within 3 s; deep links carry the app id after the first token; capability block appears before Continue; zero banned words; non-admin and no-user-token sentences shown. | T1 budget (≤ 3 min, ≤ 15 clicks, 2 pastes, 0 typed). T9 (member). T16 "Where do I get the third token?" → opens the right Slack page in 1 click. |
| 6 | Golden renders for the corpus fixtures (formatting, bot badge, reactions, replies, files, edited, deleted banner); avatars served from disk, no request leaves the machine (CSP test); old saves show initials; search highlights. | T8 (existing). T17 "Who replied second in the deploy thread, and with which reaction?" from the viewer alone. |
| 7 | A full run reads as ≤ 6 plain lines; Problems only filter; every problem has a fix button; raw ids only inside Technical log; download still redacts tokens. | T18 "Why was 'Q3 numbers' not deleted?" ≤ 2 clicks. T7 (existing, three faults). |
| 8 | Desktop: no password form, route 404, no Sign out. Server: password change e2e. Folder: dialog result or in-page browser → validated → move → old folder kept; cancel changes nothing; unwritable folder refused in words. Plugins list absent with one plugin, present with a second test plugin. **Live (Mac):** dialog comes to the front. | T19 "Move saved threads to the folder Backups on the Desktop" 0 typed characters. T20 "Replace the Bot token" ≤ 3 clicks to the right Slack page. |
| 9 | Card is ≤ 8 lines; Free fixture shows the unavailable pattern; paid + app token → on by default; message-link failure shows the new sentence in Slack and on the card; README/AGENTS/screenshots match the new names. Release gate: T1–T20 `-live -strict` on a Free and a paid workspace. | T21 "Use ChatKeeper inside a Slack workflow" (paid) ≤ 5 clicks to Workflow Builder. |

### 4.4 Risks

- **Unknowns needing a live check:** the `oauth` deep link (PR 5); the Mac folder dialog focus (PR 8); bot reaction user id (PR 3). Each has a stated fallback.
- **Reinstall for the new scope:** existing installs see plan "unknown" until they click Reinstall once. Nothing is blocked.
- **Parallel UI drift:** wording is fixed by this file; PR 9 does a single pass over all pages against section 2.

## 5. Decisions for the owner

1. **Add `team.billing:read`** to the app (the only way to read the plan). Existing installs need one "Reinstall" click. Recommended: yes.
2. **Desktop admin password: remove** (not fix). Recommended: remove on desktop, keep on server.
3. **Bots may delete, not only save,** when chosen in Who, with the warning shown. Recommended: yes; say so if bots should be save-only.
4. **Nav names "Saved threads" and "Activity"** instead of Search and Logs. Recommended: yes.
