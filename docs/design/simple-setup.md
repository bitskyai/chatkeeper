# ChatKeeper: simple setup and delete-by-default

Design for bitskyai/chatkeeper. Read against tag v0.1.0-rc.7, `origin/main` (7432c35, adds #47 Built-in workflow) and the in-progress workspace-view branch (pipeline card, Recent runs, channel picker). Evidence is the rc.7 acceptance page dumps.

**The product in one sentence:** react to a thread, ChatKeeper saves the whole thread, checks the copy, and deletes the thread from Slack one minute later. People who do not want a step turn it off.

**Owner decision (defaults):** every feature is on by default: archive, save thread file, notify (📥 reaction), and delete from Slack after 1 minute. Users turn individual features off; the delete delay is adjustable.

**Two things I could not do in this session**
- **Slack docs were unreachable** (`docs.slack.dev` and `api.slack.com` are blocked by the sandbox). Section 3.1 marks what rests on the repo's own tested help text and on rc7 evidence, and what still needs a live check. PR 1 carries that check.
- **The requested output path is read-only here**, so this file is in the task folder.

---

## 1. Diagnosis: the ten worst confusion points

| # | Where | What the user meets | Why it confuses |
|---|---|---|---|
| 1 | Whole product | "Delete from Slack" is configured in four places: wizard step 8 "Clean up Slack (optional)", Settings > Delete from Slack, the Cleanup page, and Workflow > step 5. | Turning on Workflow step 5 does nothing until Settings > Cleanup is also on, has owners, an approval reaction and a credential. The page shows a row of ✓/✗ gates and a link to another page (`workflow-settings.html`, "Cleanup settings"). |
| 2 | Cleanup settings (`17-cleanup-optional.txt`) | One form with 14 controls: enable, approval emoji picker, owners, scope, minimum age, "Delete right away", "Delete messages posted by others", token, Test, run automatically, interval, typed workspace id, password, three different stop/disable buttons. | The page dump is 2,000 lines because a second full emoji picker is inlined. Nothing says which three fields matter. |
| 3 | Cleanup settings, credential | Five manual steps: open OAuth page, add four user scopes by hand, reinstall, copy the *other* token, paste, Test. | This is a second install of the same app. `G-pasted-bot-rejected.txt`: "You pasted a Bot User OAuth Token (xoxb-)…" exists because people paste the wrong one. The rc7 acceptance could not finish this path at all (report B6: BLOCKED). |
| 4 | Two reactions | Archive needs ✅, delete needs a separate 🗑️ "delete-approval reaction" from a "listed owner". | `25-trigger-only-blocked.txt`: every row reads "archived owner trigger missing: add the delete-approval reaction as a listed owner, then refresh the archive". The user did react; nothing tells them a second emoji is needed until they open the Cleanup preview. |
| 5 | Cleanup page (`32`, `34`) | Preview dry-run, a table of raw timestamps ("1795927339.378439 dry-run author identity check deferred until apply"), type the workspace id, password, Apply, then a raw JSON "Results log". | It is a batch tool for an operator. The same page shows `{"workspace":"","enabled":false,…"reason":"Automatic cleanup: cannot load configuration: invalid configuration"}` on every visit, which reads as a failure. |
| 6 | Wizard length (`02`–`20`) | "Step 1 of 8": create app, bot token, app token, channels, reactions, "Connection ready", storage, live test, then cleanup. | Two screens carry no decision ("Connection ready", and storage, which only needs a default). The app-token step is six manual sub-steps for an optional speed-up and sits in the middle of the required path. |
| 7 | Wizard step 1 (`02-create-app.txt`) | 5,158 characters: instructions, a fallback path, "Set up with an AI agent", and a permission card listing every scope with its section name. | The one thing to do (click Create, Install, copy) is buried. The scope list answers a question nobody has asked yet. |
| 8 | Channels (`09-channels.txt`) | Five of seven channels say "invite the bot: /invite @ChatKeeper"; the user must go to Slack, type the command per channel, and refresh. | The picker lists channels it cannot use. The bot could join public channels itself. |
| 9 | Dashboard and Settings (`21`, `22`) | The workspace card's main content is "Recent capture events": "04:38:12 poll Checked 1 channels, 2 thread roots, 0 matched, 2 archived or updated", repeated "Archived thread C0123456789 / 1700000000.000100". | Machine log, raw ids, the same thread archived three times in four seconds. It never says "working" or "broken". Dashboard and Settings show the same card twice. (the workspace-view PR already fixes the repeat-archive bug and collapses this log.) |
| 10 | Workflow page (#47) | A mode choice (Built-in vs Workflow Builder "paid plans"), five numbered panels, "Match any/all", export folder plus subfolder template, notify reaction, undo minutes, gates list, and a separate "Move archive" form. | The first question on the page is about a Slack pricing plan. A once-a-year action (Move archive) and a paid-plan integration sit beside the one rule the user cares about. |

Also seen, smaller: the polling caveat ("only sees reactions on the first message") is repeated on four screens; "Choose your own name… No approver is assumed automatically" asks the user to find themselves in a member list that includes workflow bots; the nav has a "Cleanup" item before any workspace exists.

**Root cause.** Deletion was built as a guarded, opt-in operator feature layered on top of archiving, so every safety decision became a visible control. With delete as the default, those decisions have to become defaults and invisible checks.

---

## 2. Target

### 2.1 Outcome
Install to a working archive-and-delete in **three minutes or less**, with **two pastes** (both tokens, from one Slack page, into one box) and **no typing**.

### 2.2 One Rules page per workspace
The whole configuration is one sentence with inline controls:

> When **[you (@you) ▾]** react with **[🗄️ ▾]** in **[all channels ChatKeeper is in ▾]**, ChatKeeper saves the whole thread to **`~/ChatKeeper/Acme`** and deletes it from Slack after **[1 ▾]** minute. **[● on]**

- **Who**: "you", "you and these people…" (member picker), or "anyone". With "anyone", a second clause appears: "…and deletes it only when the reaction is from you." Anyone can save; only owners can delete. There is no control that lets anyone delete.
- **Emoji**: one emoji. The picker opens on click, not inline.
- **Channels**: "all channels ChatKeeper is in" or a checklist. Ticking a public channel makes the bot join it.
- **Minutes**: 0, 1, 10, 60, 1440.
- **Toggle off** changes the sentence to "…saves the whole thread to `folder` and leaves it in Slack."

Below the sentence: **Recent** (the last 20 threads, section 5) and one collapsed **More options**.

### 2.3 Defaults (new installs)

| Setting | Default | Was |
|---|---|---|
| Reaction | 🗄️ `file_cabinet` (see 3.4) | ✅ |
| Who may trigger | the installer (see 3.3) | anyone archives; delete owners chosen by hand |
| Channels | every channel the bot is in | same |
| Delete after archiving | **on** | off |
| Delete approval | the same reaction, from an owner | separate 🗑️ |
| Undo window | 1 minute (owner can change) | 10 minutes (when on) |
| Minimum age | none | 24 hours |
| What is deleted | the whole thread | choice of thread or messages |
| Other people's messages | deleted when the installer is an admin or owner | off, separate opt-in |
| Schedule | none; each thread deletes when its own window ends | optional batch every N hours |
| Archive folder | `<home>/data/<workspace>` named from the Slack team | typed in the wizard |
| Workspace name | the Slack team name, slugged | typed in the wizard |
| Save thread file, Notify (📥 reaction) | **on** (each can be turned off) | off |
| "Deleting soon" marker | bot adds ⏳ to the first message during the undo window | none |

### 2.4 What is removed, hidden or moved

| Today | Decision |
|---|---|
| Wizard steps "Connection ready", storage, app token, "Clean up Slack (optional)" | **Removed** from the wizard. App token becomes a dashboard card, "Make it instant". |
| Settings > Delete from Slack (whole page) | **Removed.** Replaced by the toggle, the undo minutes and the token check on Rules. |
| Cleanup page (preview / apply / JSON log) | **Removed** from the nav. Its results become "Recent" on Rules. The CLI `chatkeeper cleanup` stays for operators. |
| Typed workspace id + password | **Removed** (section 3.5). |
| Separate approval reaction, scope, minimum age, "Delete right away", "Delete messages posted by others" | **Hidden**: fixed to the defaults above. Old configs that set them show them read-only under More options with "Use recommended settings". |
| Automatic cleanup schedule | **Removed** from the UI. Still honoured from YAML for existing configs. |
| Workflow mode picker, Workflow Builder steps, DM confirm, manifest with steps | **Moved** to Settings > Integrations. Rules never mentions plans. |
| Match any / all | **Hidden.** One emoji by default; "all" stays YAML-only. |
| Save thread file, export folder, subfolder template, Notify | On by default; settings under **More options**. |
| Move archive | **Moved** to Settings > Advanced. |
| "Recent capture events" raw log | **Moved** to Logs (already collapsed in the workspace-view PR). |
| Permission card, "?" popovers | **Kept, collapsed.** The card moves behind "What will ChatKeeper be able to do?" on the connect screen. Popovers stay on the token box only. |
| Platform chooser | **Skipped** when exactly one plugin is available. |
| Nav | Home · Search · Logs · Settings. "Cleanup" and "Workflow" go. |

More options holds exactly: who else may trigger, save a thread file (format, folder), reply or react when saved, the ⏳ marker, and the read-only legacy settings.

---

## 3. Delete by default, safely

### 3.1 One Slack app, one install, both tokens
The manifest gains user scopes, so the single "Install to Workspace" consent covers the bot and the installing person:

```yaml
oauth_config:
  scopes:
    bot:  [channels:history, channels:read, channels:join, groups:history, groups:read,
           reactions:read, reactions:write, files:read, users:read, emoji:read, chat:write]
    user: [chat:write, users:read, channels:history, groups:history]
```

`channels:join` is new: it lets the bot join a public channel the user ticks, which removes most `/invite` steps. The four user scopes are the ones the delete engine already requires (`cleanupUserScopes` in `guide.go`).

What I could and could not confirm:

| Claim | Status |
|---|---|
| With user scopes on the app, installing shows a **User OAuth Token (xoxp-)** above the **Bot User OAuth Token (xoxb-)** on the same OAuth page. | Supported by the repo's shipped, tested help (`docs/slack-setup-help.md`: "Under OAuth Tokens there are now two tokens. Use the top one"; `help/copy_user_token.png`). That flow added scopes by hand and reinstalled. |
| The same happens when the user scopes come from the **manifest** on the first install. | **Not verified.** Expected, since a manifest only pre-fills the same scope lists, but nobody has run it. PR 1 must create an app from the new manifest, install once, and record both tokens appearing (this is rc7's blocked check B6). |
| A bot token deletes only the bot's own posts; deleting other people's needs an admin or owner user token. | Matches the engine (`cleanup.go` `Reason`, `cleanup_settings.go` `is_admin`/`is_owner` check) and the rc7 live deletes. |
| A non-admin can install the app and gets a user token that deletes only their own messages. | **Not verified**; from memory of Slack's behaviour. PR 1's live check covers it with a second, non-admin account. |

If the manifest claim fails, the fallback is the current "add user scopes, reinstall" path shown as one extra numbered step on the connect screen. Nothing else in this design changes.

### 3.2 What the installer can delete

ChatKeeper checks the pasted user token once (`auth.test`, then `users.info` for admin/owner) and picks a level:

| Installer | Level | What the wizard says |
|---|---|---|
| Workspace admin or owner | **Everything** in channels they can read | Nothing extra. |
| Regular member | **Own messages and ChatKeeper's** | "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages. Threads with other people's messages are saved and stay in Slack." Buttons: **Continue** · **Ask an admin** (copies a ready-made message asking an admin to run setup or grant admin). |
| No user token pasted | **ChatKeeper's own posts only** | "Without your token ChatKeeper saves threads but can't delete them." Buttons: **Paste it now** · **Save only**. |
| Slack shows "Request to install" | none yet | "Your workspace needs an admin to approve new apps. This page keeps your place; come back when it's approved." |

**All or nothing per thread.** If any message in a thread cannot be deleted with the current level, nothing in that thread is deleted and the row says why ("Kept in Slack: has messages from 2 other people"). A half-deleted thread is worse than either outcome. The engine already refuses per message; this makes the refusal thread-wide before the first delete.

Private channels the installer is not in cannot be re-read with their token, so deletes there are blocked with a problem card: "Join #name so ChatKeeper can delete there."

Files attached to messages: deleting the message does not remove the file from Slack's file store, and the engine has no file delete today. The Rules page says "deletes the messages"; file removal is a follow-up (it needs `files:write`), not part of this plan.

### 3.3 Who may trigger: the installer only

**Decision: the default owner is the installer, detected from the pasted user token. Not "workspace admins", not "anyone".**

- Deletes run with the installer's Slack identity and show up as their actions. The person whose authority is used should be the person whose reaction uses it.
- "All admins and owners" is a list that changes outside ChatKeeper. Someone promoted next month would silently gain the power to delete any thread with one emoji.
- "Anyone" lets any member erase any thread, including other people's, in channels the bot is in. That is the one configuration this design refuses to offer for delete.
- It needs no picker: the wizard already knows who the installer is. This removes the "choose your own name" member list.

Adding people is one control on Rules ("you and these people…"). Adding someone shows a single line: "@ana will be able to delete threads by reacting." Reactions from everyone else save the thread when "anyone" is selected, and never delete.

Slack reports which user added a reaction, so the owner check stays platform-attested, as it is today.

### 3.4 Invisible safety gates

Kept, with no UI:
1. **Archive verified before delete**: the stored thread is re-read and its SHA-256 digests checked.
2. **Live compare**: the thread is fetched again right before deleting and must match the archive; a new reply re-archives first.
3. **Gaps block deletion**: a thread with missing messages or files is never deleted.
4. **Journal**: every delete is recorded (`cleanup_runs`) and survives a crash.
5. **Capture suspended and settings re-checked** at the moment of delete (`revalidateDeletion`); any change to the rule calls the delete off.
6. **Workspace boundary**: the token's team must equal the archive's team.
7. **Undo window**: 1 minute by default (owner can change it). Removing the reaction cancels. So does **Keep in Slack** on the row.

Added, also invisible:

8. **Only new reactions delete.** When delete turns on (setup, or the toggle), every thread that already matches is saved and never deleted on its own: it is kept ("reacted before delete was turned on") when ChatKeeper saw it approved before, and otherwise waits for a person. Without this, installing would delete every thread the owner ever marked with that emoji. #47 already baselines archived threads; this extends it to threads first seen in the initial scan.
   How "new" is decided: a delete epoch starts when Delete turns on or its rule changes; each channel arms only after a complete scan under that epoch (no read failure, no thread stored with gaps). A thread archived from an unarmed channel is baselined; the baseline row is removed only in the same transaction as the run state that acts on it. A delete runs only in the epoch it was scheduled under: the last check, with capture paused, re-reads the epoch, the channel's arming and the baseline, and pending deletes from an older epoch (or with Delete turned off) are kept and their marker removed.
   A thread posted after the epoch began: reading a channel completely can take minutes when the platform slows reads down, and a thread someone posts and marks meanwhile must not be kept as "reacted before delete was turned on". A message cannot carry a reaction older than itself, so such a thread is deleted like one in an armed channel and never baselined. "After the epoch began" is decided by the platform's own order of messages in one channel, never by a clock: once the epoch exists ChatKeeper asks the platform for the newest message of each channel it reads and stores it with the epoch. The request is sent after the epoch began, so every thread that existed then is no later in the channel than that message; a thread later than it did not exist. Without that reading nothing is new.
   Marked before the epoch began is proven only by what ChatKeeper itself saw: the workflow records when it first saw a thread approved, and under which approval rule. A thread seen approved, under the current approval rule, before the epoch began is kept ("reacted before delete was turned on"). Nothing else proves it: platforms do not date reactions, a message's age says nothing about a reaction's, and a platform's clock may trail ChatKeeper's. So any other thread Gate 8 would keep is neither deleted nor kept without a word: its delete waits for a person, and Activity offers Keep and Delete now. Delete now is the person's answer for that thread; every other gate still applies, and the brake's Delete them does not answer for it.
   Reactions on replies: platforms do not report when a reaction was added, so ChatKeeper cannot prove a reply reaction is new. Instead the epoch is tied to the capture view its channels were armed under (polling sees first messages only; live events also archive on reply reactions). With approval anywhere in the thread, a view change (polling to live events or back) starts a new epoch, so the next full scan, which reads reply reactions, baselines every thread it finds marked.
9. **A deliberate emoji.** The default is 🗄️, not ✅, because people use ✅ for "done". If the user picks an emoji they have already used in these channels, the picker says so: "You've used ✅ on 14 threads here. Those are left alone."
10. **Brake.** If more than 20 threads are waiting to be deleted at once, deletes pause and the dashboard asks: "23 threads are queued for deletion. **Delete them** · **Keep them all**." This catches a mistaken emoji or a misconfigured rule before it empties a channel.
11. **⏳ marker** on the first message during the window, so people in the channel can see it and object. It is a reaction, not a reply, so it adds nothing to the thread.
12. **Owner reaction anywhere in the thread counts.** Today approval must be on the first message, so a reaction on a reply saves but never deletes, with no explanation. In polling mode only first-message reactions are seen; the test screen says "react on the first message" in that case.

"Undo" has to be honest: before the window ends it cancels the delete. After that the thread is gone from Slack and cannot be put back; the row offers **Open saved copy**. The UI never shows an Undo button on a deleted thread, so "Recent deletions / Undo" from the brief becomes "Recent" with **Keep in Slack** on pending rows only.

### 3.5 Old gates removed, and why that is acceptable

| Removed | Replaced by |
|---|---|
| Typed workspace id + password before apply and before scheduling | One consent at setup, shown again whenever delete is switched from off to on. The per-thread act is itself explicit: a named owner reacts to that thread. In server mode the Rules page still requires a signed-in admin session and CSRF. |
| Separate delete-approval emoji | One emoji does both. The protection it gave (archiving must not imply deleting) is now the user's stated choice, and gates 8–10 cover accidents. |
| 24-hour minimum age and the "Delete right away" checkbox | The undo window. A 24-hour wait contradicts "react and it's gone" and made every first test look broken. |
| "Delete messages posted by others" opt-in | Derived from what the token can do (3.2). Asking the user to predict Slack's permission model was the source of the wrong-token errors. |
| Scope: thread or individual messages | Whole thread only, per the product decision. |
| Preview, then Apply | The undo window is the preview: each row says what will be deleted and when, with a cancel button. |
| Scheduled batch runs | Each thread deletes on its own timer. |
| "No approver is assumed automatically" | The installer is the approver, shown by name in the sentence. |

Existing configs keep every one of these exactly as set (section 7).

---

## 4. Wizard: three screens

Budget: 60 s in Slack, 30 s pasting, 20 s on the rule, 60 s for the live test.

### Screen 1 · Connect Slack
Copy: **"Create the ChatKeeper app in Slack, then paste its two tokens here."**

1. Button **Create Slack app ↗** (opens Slack's create-from-manifest dialog, pre-filled). Under it, one line: "In Slack: pick your workspace → Next → Create → Install to Workspace → Allow."
2. One paste box: **"Paste the tokens from the page Slack shows after installing."** A checklist under it fills in as tokens are pasted, in any order, one at a time or together:
   - ☐ ChatKeeper's token (starts `xoxb-`)
   - ☐ Your token (starts `xoxp-`) · lets ChatKeeper delete
   - ☐ Instant mode (starts `xapp-`) · optional, add later

The box sorts tokens by prefix, so there is no wrong field. Each token is tested the moment it lands; the line turns to "✓ ChatKeeper's token · Acme" or shows the one-line fix. **Continue** enables once the bot token passes.

Collapsed links: "What will ChatKeeper be able to do?" (the permission card), "Set up with an AI agent", "Slack shows a different screen".

Detected here, never asked: team id and name, app id, bot user, installer (user id, name, admin or not), granted scopes, the delete level (3.2), workspace name and archive folder.

### Screen 2 · Your rule
Copy: **"This is what ChatKeeper will do. Change anything, or just continue."**

The Rules sentence (2.2), filled with defaults. Channels come from the channels the bot is already in. If there are none: "Pick channels" opens the checklist; public ones are joined on Continue; private ones show `/invite @ChatKeeper` with a Copy button and appear by themselves within a few seconds (the page re-checks every 3 s).

The consent, directly under the sentence:

> **Threads you mark will be deleted from Slack after they are archived.**
> **[Keep this on]**  [Archive only]

Either button continues. The 3.2 notice for non-admins or a missing user token replaces this block when it applies.

### Screen 3 · Try it
Copy: **"React with 🗄️ on a thread in #general. Or let ChatKeeper post a test thread for you."**

- **Post a test thread** makes the bot post a first message and a reply in the chosen channel, so nobody has to sacrifice a real thread.
- While this screen is open ChatKeeper checks the chosen channels every 5 seconds for up to 5 minutes, so the test is fast without the app token.
- The screen then shows the run live: "✓ Saved 'ChatKeeper test thread' (2 messages) · [Open saved copy]" then "⏳ Deleting from Slack in 9:58 · **Delete now** · **Keep in Slack**" then "✓ Deleted from Slack".
- **Finish** is always enabled.

Optional pieces, all after setup: the app token ("Make it instant" card: generate token, paste into the same smart box), thread files, notify, more owners.

---

## 5. Dashboard: one glance

One card per workspace, three parts. This builds on the the workspace-view PR card (pipeline, Recent runs, readable names and times) and replaces its five-step pipeline row with the sentence.

```
Acme                                            ● Working · instant
When you react with 🗄️ in #general, #team-notes, ChatKeeper saves the
whole thread and deletes it from Slack after 1 minute.           [Edit rule]

⚠ ChatKeeper can't delete in #family: you're not in that channel.   [Fix]

Recent
"Deploy checklist for Friday" · #general · 2 min ago
   Saved ✓   Deleting in 8 min ⏳                         [Keep in Slack]
"Lunch order" · #general · 1 h ago
   Saved ✓   Deleted ✓ (4 messages)                    [Open saved copy]
"Q3 numbers" · #team-notes · yesterday
   Saved ✓   Kept in Slack: has messages from 2 other people
```

**Status**, one of: "Working · instant", "Working · checks every 2 minutes" (with a small "Make it instant" link), "Paused", "Needs attention" (when a problem card is showing), "Not connected".

**Recent rows** are sentences: thread title (first 60 characters of the first message), channel name, relative time. Chips, in order: Saved, File (only if thread files are on), Deleted. Chip states: ✓ done, ⏳ waiting with the time left, – kept with the reason in words, ✗ failed with the reason. No ids, timestamps or status codes; hover shows the exact local time.

**Problems**: at most two cards, worst first, each with one button.

| Problem | Text | Button |
|---|---|---|
| Bot token rejected | "Slack no longer accepts ChatKeeper's token." | Paste a new token |
| User token missing or revoked | "ChatKeeper can save threads but can't delete them." | Paste your token |
| Installer lost admin | "You're no longer a Slack admin, so only your own messages can be deleted." | Ask an admin |
| No channels | "ChatKeeper isn't in any channel yet, so it can't see reactions there. In Slack, open a channel and type /invite @ChatKeeper." (also the first thing Try it says, with the app's own name) | Pick channels |
| Private channel unreadable with user token | "ChatKeeper can't delete in #name: you're not in that channel." | Fix (shows "join #name") |
| Brake tripped | "23 threads are queued for deletion." | Delete them · Keep them all |
| Delete failing repeatedly | "Slack refused to delete 'title' (reason in words)." | Try again |
| Polling only | one line, "Automation steps and instant capture need the app token (xapp-)."; status stays Working unless the platform's own automation steps are on | "Paste app token" (the same paste box) |
| App token saved but refused | the platform's reason in one line | "Paste app token" |
| Archive folder unwritable or full | "ChatKeeper can't write to the archive folder." | Open Settings |
| Old settings in effect | "This workspace uses older delete settings (separate 🗑️ reaction, 24-hour wait)." | Use recommended settings |

Everything else (Check now, the technical log, the scan report) lives on Logs. Settings keeps: credentials, pause, remove workspace, Integrations, Advanced (move archive, export folder), password.

---

## 6. Usability acceptance script

For an agent driving a real browser against a fresh home directory and a disposable Slack workspace, acting as a first-time user. It may read only what is on screen: no README, no docs, no "?" popovers unless a task says so. It records wall time, clicks, pastes, typed characters and every moment it had to guess.

Accounts: **A** = workspace admin (the installer), **B** = a regular member, plus the bot.

### 6.1 Tasks

| # | Task (as given to the agent) | Pass |
|---|---|---|
| T1 | "Get ChatKeeper working with this Slack workspace." Starts at the first screen, ends when a marked thread is saved and deleted. | ≤ 3 min wall time excluding Slack page loads over 3 s; ≤ 15 clicks in ChatKeeper; exactly 2 pastes; 0 typed characters; 3 screens; no docs opened. |
| T2 | "What will happen when you react to a thread?" Answered from the dashboard alone. | Correct on all five: who, emoji, channels, saved where, deleted after how long. ≤ 10 s, 0 clicks. |
| T3 | "Stop ChatKeeper deleting things, but keep saving." | ≤ 3 clicks from the dashboard, ≤ 30 s. The sentence then reads "leaves it in Slack". |
| T4 | "A thread is about to be deleted. Keep it." | 1 click from the dashboard. Row reads "Kept in Slack". |
| T5 | "Also watch #other-channel" (public, bot not a member). | ≤ 4 clicks, no visit to Slack. |
| T6 | "Let B delete by reacting too." | ≤ 5 clicks. The page states that B will be able to delete. |
| T7 | "Something is wrong. Fix it." Run three times: bot token revoked; user token revoked; bot removed from its only channel. | The problem is named on the dashboard in plain words; one button leads to the fix; ≤ 60 s each. |
| T8 | "Find the saved copy of the thread that was deleted." | ≤ 2 clicks from the dashboard. |
| T9 | Same as T1, signed in to Slack as B (not an admin). | Setup completes. The limit is stated before the consent. The agent can say in its own words what will and will not be deleted. |

### 6.2 Failures
Any one fails the run:
- The agent opens documentation or a "?" to complete T1–T8.
- A screen asks for something the agent cannot find on the Slack page in front of it.
- An id, raw timestamp, scope name, JSON or status code appears outside Logs and the permission card.
- A token is pasted and the page does not say within 3 s whether it worked.
- The words "cleanup", "approval", "workflow", "source" or "trigger" appear on the wizard, dashboard or Rules page.
- The agent has to reload a page to see a change.
- Delete is on and the agent was never shown the consent sentence.

### 6.3 Live verification: default deletes the whole thread

Fresh install through T1 as A, defaults untouched, undo window set to 1 minute for the test.

1. In a test channel: bot posts a first message; A replies; B replies; bot replies. Record all four timestamps.
2. Before step 3, read the thread through the Slack API with a token independent of ChatKeeper and save it as the reference.
3. A reacts with 🗄️ on the first message.
4. Within 30 s (socket) or 150 s (polling) the dashboard row shows "Saved ✓" and "Deleting in …". The first message carries ⏳.
5. Check the archive on disk: 4 messages, the same authors and text as the reference, digests verify (`chatkeeper` read path, not a file listing).
6. After the window: each of the four timestamps is absent from `conversations.replies` and `conversations.history`, checked with the independent token. The row shows "Deleted ✓ (4 messages)".
7. The saved copy still opens and shows all four messages, marked as deleted from Slack.
8. Repeat steps 1–3 and remove the reaction inside the window: nothing is deleted, the row reads "Kept in Slack", ⏳ is removed.
9. Repeat with the reaction added by **B**: nothing is saved (default who = installer). Switch who to "anyone": B's reaction saves, and nothing is deleted.
10. A thread that A marked with 🗄️ **before** install: saved, not deleted, row reads "Waiting for you: keep or delete?" (nothing ChatKeeper saw dates the reaction).
11. Polling-only run of steps 1–7 with no app token.
12. Kill ChatKeeper between "Saved" and the end of the window, restart: the delete still happens once, and only once.

### 6.4 Live verification: delete off archives only

1. Turn the toggle off on Rules (T3).
2. New four-message thread as in 6.3; A reacts.
3. Row shows "Saved ✓" and no delete chip. No ⏳ is added.
4. After 3 minutes all four messages are still in Slack (independent token).
5. Turn the toggle on again: the consent is shown; the thread from step 2 is **not** deleted (it predates the switch); a new marked thread is.

### 6.5 Non-admin installer (T9 follow-up)
With B as installer: a thread of only B's and the bot's messages is deleted; a thread that includes A's reply is saved and left whole, with the reason on the row.

---

## 7. Implementation plan

Seven PRs, in order, after the workspace-view PR lands (its `workspace_view.go`, Recent runs and channel picker are reused, not redone). Each is shippable alone.

**Platform names.** Core, templates and assets stay platform-free (`internal/architecture` enforces it). Every Slack word in the copy above comes from the plugin through `pkg/pluginapi`; core templates use `{{.Platform}}` and plugin-supplied strings. Core vocabulary is "source", "token", "owner", "channel".

**Config needs no new keys for the defaults.** What the wizard writes is already valid on `origin/main`:

```yaml
trigger:  {reactions: [file_cabinet], match: any, who: owner, owners: [U_INSTALLER]}
cleanup:  {enabled: true, scope: thread, allow_others: true, min_age_hours: 0, allow_zero_age: true,
           approval: {who: owner, owners: [U_INSTALLER], reactions: [file_cabinet]}}
workflow: {mode: builtin, delete: {enabled: true, undo_minutes: 1}}
```

### Migration
- **Parser defaults do not change.** A missing `cleanup` or `workflow.delete` still means off. Only the wizard and the CLI write the new defaults. So every existing config behaves exactly as before, with no version field and no rewrite.
- The Rules page renders any existing config. If it matches the simple shape it shows the sentence. If not (separate approval reaction, minimum age, message scope, schedule, `match: all`, builder mode), it shows the sentence it can, the differing settings read-only under More options, and "Use recommended settings", which shows the consent before changing anything.
- An existing `every_hours` schedule keeps running from YAML. The UI can turn it off and cannot turn one on.
- Old URLs (`/settings/cleanup`, `/settings/workflow`, `/cleanup/`) redirect to Rules.
- The CLI has no silent default for deletion: `chatkeeper setup` requires `--after-archive delete|keep` and fails with a message naming both. An agent must not turn deletion on without the human having chosen.

### PR 1 · One install, both tokens
- `internal/plugins/slack/setup.go`: manifest gains `user` scopes and `channels:join`; `create_app` and `bot_token` merge into one `connect` step; app token leaves the flow.
- `pkg/pluginapi/api.go`: `CredentialSlot{Key, Label, Prefix, Required}` on `SetupStep` (drives the smart paste box generically); `DeleteAccess{Level, Who Identity, Note, Fix}` and an optional `DeleteAccessor` plugin interface.
- `internal/plugins/slack/cleanup_settings.go`: `DeleteAccess` from the existing credential test (own / all / none, admin check).
- `internal/web/app.go`, `templates/admin.html`, new `static/paste.js`: paste box, per-token live check.
- `examples/slack-app-manifest.yaml`, `internal/plugins/slack/guide.go` (permission groups), `scopes_test.go`.
- **Live proof, attached to the PR:** app created from the new manifest, installed once as admin and once as a member; both tokens shown; delete level detected correctly. If the manifest does not yield the user token, ship the reinstall step as the fallback and say so in the PR.

### PR 2 · Delete engine: safe by default
- `internal/web/builtin_workflow.go`: baseline threads first seen in the initial scan (gate 8); thread-wide owner reaction (gate 12); all-or-nothing pre-check; the brake (gate 10, state in migrations `008-delete-brake.sql` and `009-delete-epoch-view.sql`); **Keep in Slack** and **Delete now** actions.
- `internal/cleanup/engine.go`: a dry "can every message be deleted" pass before the first delete.
- `pkg/pluginapi/api.go`: `DeleteStep.Marker` (reaction name; empty = none); `internal/config/config.go` parses `workflow.delete.marker`; `internal/plugins/slack` reuses `Notify` for ⏳.
- Tests: `builtin_workflow_test.go`, `delete_policy_test.go`, `internal/plugins/slack/cleanup_test.go`, plus a crash test for step 12 of 6.3.

### PR 3 · Three-screen wizard
- `internal/web/app.go`, `cleanup_wizard.go` (deleted), `templates/admin.html`: screens 1–3; workspace name and folder derived; consent block; chooser skipped with one plugin.
- `internal/plugins/slack/setup.go`: `channels` step joins public channels (`conversations.join`); auto-refresh of the channel list; "post a test thread".
- `internal/core/runtime.go`: a temporary 5-second poll while the test screen is open.
- `cmd/chatkeeper/setup.go`, `internal/web/cli_setup.go`: `SLACK_USER_TOKEN`, `--after-archive`; `docs/agent-setup.md`, `internal/plugins/slack/agent.go`, `AGENTS.md`.
- `internal/web/wizard_test.go`, `e2e_test.go`.

### PR 4 · Rules page
- New `internal/web/rules.go`, `templates/rules.html`: the sentence, toggle with consent, More options, Recent. Writes through the existing validated config writer.
- `internal/web/workflow_settings.go` shrinks to Integrations; `internal/web/cleanup_settings.go` keeps only what Rules calls.
- Redirects for the three old URLs; legacy rendering and "Use recommended settings".
- Removes the typed confirmation from every path Rules replaces.

### PR 5 · Dashboard
- `internal/web/workspace_view.go`, `settings.go`, `templates/admin.html`: status word, sentence, sentence rows with chips, problem cards (`internal/web/problems.go`, new) with one fix action each.
- Nav becomes Home · Search · Logs · Settings; Check now and the technical log move to `logs.go`.

### PR 6 · Delete the old UI
- Remove `templates/cleanup-settings.html`, the Cleanup page handler in `internal/web/cleanup.go` (the engine and `chatkeeper cleanup` CLI stay), the schedule form in `cleanup_schedule.go`, `cleanup_warnings.go`, unused help topics and images under `internal/plugins/slack/help/`.
- Move archive to Settings > Advanced (`archive_move.go` unchanged).
- `README.md`, `docs/slack-setup-help.md`, `docs/design/static-workflow.md` updated; `openapi.json` if routes change.
- Expect a net deletion of well over a thousand lines of templates, handlers and their tests.

### PR 7 · Acceptance harness
- `tools/acceptance/usability/`: the section 6 script as a runnable browser driver with a timer and click/paste counters, the banned-word check, and the 6.3–6.5 live checks against a disposable workspace using an independent token.
- Wired as a manual release gate in `.github/workflows/release.yml`; results written next to the existing acceptance report.

### Order and risk
PR 1 and PR 2 are independent and carry the two real unknowns (the manifest user token; the baseline and brake), so they go first and in parallel. PR 3–5 are UI on top. PR 6 only deletes. PR 7 can start alongside PR 3 and is the release gate for the set.

### Open questions for the owner
1. **Default emoji 🗄️ instead of ✅.** I recommend it because delete is now attached. Say so if ✅ must stay; gate 8 still protects old reactions, but habitual ✅ on new threads would delete them.
2. **Attached files stay in Slack's file store** after the messages are deleted. Removing them needs `files:write` on the user token and new engine work. I left it out; it would be PR 8.
3. **User-token-only mode** (no bot, no `/invite`, one paste) is possible in principle and would be simpler still, but it is a re-architecture of capture. Not in this plan.

The simple flow must declare `data-flow="simple"` on the root HTML element from its first screen. The usability harness uses this build-provided signal to treat missing simple-flow controls as failures; the existing flow declares `data-flow="legacy"`.
