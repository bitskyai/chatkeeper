# Built-in workflow (any plan, including Free)

Status: implemented on `feat/free-plan-static-workflow`, stacked on
`feat/slack-workflow-steps` (#46).

Workflow Builder custom steps (#46) need a paid plan: Slack's docs say "you
cannot: Develop custom workflow steps using a Free plan"
(https://docs.slack.dev/workflows/workflow-steps). On a Free workspace,
ChatKeeper runs the same steps itself, in a fixed order, whenever the archive
reaction is used. Nothing has to be built in Slack, and every step is set in
**Settings > Workflow** or in the config file.

```
reaction ──▶ 1 Archive ──▶ 2 Save thread file ──▶ 3 Notify ──▶ 4 Delete from source
            (always on)    (optional, off)        (optional,    (optional, OFF by default,
                                                   off)          undo window + every cleanup gate)
```

## 1. Modes

| Mode | Who runs the steps | Plans | Config |
|---|---|---|---|
| **Built-in workflow** (default) | ChatKeeper, on the trigger reaction | any, including Free | `workflow.mode: builtin` |
| **Workflow Builder steps** | Slack Workflow Builder calls ChatKeeper (#46) | paid only | `workflow.mode: builder` |

The two modes never both run, so a reaction can't fire one thread twice.
Existing configs with `workflow_steps: true` and no `workflow.mode` keep
builder mode. `workflow_steps` stays as a legacy key, and Settings writes it so
it always matches the mode.

**Plan detection.** ChatKeeper doesn't detect the plan. `team.info` documents
no plan field: its team object has only `id`, `name`, `domain`,
`email_domain`, `icon`, `enterprise_id` and `enterprise_name`, and it needs a
new scope, `team:read` (https://docs.slack.dev/reference/methods/team.info).
The mode picker states the paid-plan requirement, and builder mode keeps the
existing "Live events are not set up" warning. The default (built-in) works on
every plan, so a wrong guess can't break anything.

## 2. Config schema

Each workspace takes these keys. The values shown are the defaults.

```yaml
workspaces:
  - id: team
    platform: slack
    channels: auto                      # step 1 scope: auto or [C…]
    trigger:                            # step 1: the reaction rule (unchanged)
      reactions: [white_check_mark]
      match: any                        # any | all
      who: any                          # any | owner (then owners: [U…])
    storage: {type: folder, path: …}    # step 2: archive folder (move it in Settings)
    export_dir: /abs/path               # step 3 root (default <home>/exports/<id>)
    cleanup: {…}                        # step 4 gates (unchanged, see Settings > Cleanup)
    workflow:
      mode: builtin                     # builtin | builder
      save_file:
        enabled: false
        format: markdown                # json | markdown (md) | text (txt)
        folder: ""                      # subfolder template: {channel} {workspace} {yyyy} {mm} {dd}
      notify:
        enabled: false
        reaction: ""                    # e.g. inbox_tray; must differ from trigger and approval reactions
        reply: false                    # post a short reply in the thread
      delete:
        enabled: false
        undo_minutes: 10                # 0–1440
```

Validation fails the whole config (as every other key does) when:

- `mode` is not `builtin` or `builder`, or it contradicts `workflow_steps`;
- `format` is not one of the accepted names;
- `folder` is longer than 200 bytes, is absolute, has a `..` segment, has more
  than 4 segments or contains a NUL byte;
- the notify `reaction` equals a trigger or approval reaction. The bot's own
  reaction would then keep a thread triggered, or approved for deletion, after
  the person removed theirs;
- `notify.reply` is combined with `delete.enabled`. The reply would itself be
  archived and then deleted, or would block the delete because it is another
  author's post. Use a notify reaction instead;
- `undo_minutes` is outside 0–1440.

Settings also refuses to turn on Delete while cleanup (Settings > Cleanup) is
off. The YAML doesn't refuse this, but at run time the step reports
`cleanup is turned off` and deletes nothing.

## 3. Step order and semantics

The plugin's runtime captures a thread when its root matches the trigger (as
before). After every save of a thread, the host queues the thread for the
built-in workflow, without blocking. One worker processes threads in order,
and a 30-second timer wakes it for due deletes and retries. On each run it
re-reads the stored, verified snapshot and does the following.

1. **Archive** (always on). The snapshot exists and the stored root still
   matches the trigger. If the root no longer matches (the reaction was
   removed), the run is marked `trigger removed`. Any scheduled delete goes
   back to waiting, which is the undo. Nothing else runs.
2. **Save thread file** (#46's `save_thread_file` code). The file goes to
   `<export_dir>/<expanded folder>/<YYYY-MM-DD title> <root>.<ext>`. The
   name is fixed by the first save: later saves (after the root, and so the
   title, was edited) reuse that file. ChatKeeper records every thread file
   it writes (workspace, export folder, path, channel, root, SHA-256 of the
   bytes) in its state database and only ever replaces or removes a file it
   recorded for this very thread whose bytes are unchanged. A name taken by
   any other file (another channel's thread at the same timestamp, the
   user's notes, an export the user edited) is left alone, logged when it
   was an edited export, and the new file gets ` (2)`, ` (3)`, … It is
   written through `os.Root` with `O_EXCL|O_NOFOLLOW` and a temp file plus
   rename, and each template segment is passed through `fileSafe`. The step is
   **idempotent**: the file name depends only on the thread, and the step
   records a SHA-256 of the rendered file without `exported_at`. It writes
   again only when that content changed (new replies, edits, reactions). The
   same content is never written twice, so removing and re-adding the trigger
   writes nothing.
3. **Notify**. It adds the notify reaction to the root and/or posts one reply
   ("Archived by ChatKeeper · saved as … · <archive link>"). It runs once per
   thread, at least once: a crash between posting and recording can repeat it.
   `already_reacted` counts as success.
4. **Delete from source**. It runs only when steps 2 and 3, if enabled, have
   succeeded. A failed save never leads to a delete. Then:
   - **Approval.** The cleanup approval reaction must come from a cleanup owner
     on the archived root. Slack reports who reacted, so this is attested by
     the platform, unlike a Workflow Builder Person input. Without it the step
     is `waiting for approval`. The trigger reaction and the approval reaction
     may be the same emoji only if cleanup is set up that way.
   - **Undo window.** On first approval the step is `scheduled` at
     now + `undo_minutes`. Removing the approval reaction or the trigger
     reaction before then cancels it, and it goes back to waiting.
   - **At the due time**, ChatKeeper refreshes the archive from the source
     (`ArchiveNow`), re-checks the trigger and the approval on the fresh
     snapshot, and then calls the same `deleteArchivedThread` that #46's
     Delete step uses. That means: cleanup enabled, a run claimed in
     `cleanup_runs` (only one at a time), **capture suspended**, the archive
     complete (no gaps), the owner approval on the root, the minimum age, a
     preview bound to its proof (`ApplyBoundThread`), and the deletion
     credential.
   - **Revalidated under suspension.** Right before anything is deleted, with
     capture suspended (which also reloads the configuration), ChatKeeper
     re-reads the running configuration. If the mode, Delete, the undo
     window, the trigger or cleanup settings, storage or channels changed
     since the job started, the delete is called off (`waiting`) and checked
     again under the new settings. The trigger and approval are checked again
     on the exact snapshot the delete is bound to.
   - **Export matches the delete.** If Save thread file is on and that
     snapshot differs from what was saved (replies or edits the final refresh
     captured), the file is rewritten first; if that fails nothing is
     deleted.
   - **Minimum age.** `deferred` (the cleanup minimum age) re-schedules the
     step at the eligible time. `cleaned` or `deleted` means done.

### Failure and retry

| Outcome | Run state | Next attempt |
|---|---|---|
| success | `done` | never, except save_file when the file content changes |
| failure (write error, source/API error, capture paused, cleanup busy or off, gate not met) | `failed`, attempts+1 | retries after 1, 5, 15 and 60 min; after the 5th failed attempt it waits |
| remove + re-add the trigger | resets `failed` steps to pending | immediately |

Every step result is logged (`built-in workflow step`, with workspace,
channel, root, step, status and a redacted error). Deletes are also recorded
in `cleanup_runs`. Settings shows the last 20 runs.

### Idempotency and enabling a step later

- **One row per thread.** `builtin_workflow_runs(workspace, channel, root)`
  holds each step's state, attempts, last error, the saved path and proof, and
  the next due time. Re-triggering a thread that is already done changes
  nothing.
- **Existing threads.** Turning a step on doesn't apply it to threads that
  were already archived. When a step changes from off to on (noticed when
  Settings saves, at startup, or on the next event after a YAML reload), every
  thread already in the archive is marked `skipped` for that step. This
  matters most for Delete: enabling it never deletes your backlog. Turning a
  step off and on again re-baselines it.

## 4. Archive location (step 1)

`storage.path` was set once in the setup wizard and couldn't be changed
afterwards. **Settings > Workflow > Archive > Move archive** changes it safely:

1. The new folder must be an absolute path that doesn't exist yet or is an
   empty folder. It can't overlap this or any other workspace's archive. In
   server mode it must be inside the data root. Overlap is checked on real
   paths: symlinks are resolved through the nearest existing ancestor, so a
   folder that doesn't exist yet below a symlink is still caught.
2. ChatKeeper claims a `cleanup_runs` slot (so no cleanup runs during the
   move), takes the workflow lock, and **suspends capture**.
3. It copies the tree into a temporary sibling folder. Symlinks are refused,
   modes are kept, and every file and folder is fsynced.
4. It verifies the copy: it opens it as an archive, checks that it has the
   same thread keys, and checks that every thread reads back (digest-verified)
   with the same `manifest.json`.
5. It renames the copy into place and fsyncs the parent folder (and any
   parents it created), so the move survives a power loss, then updates
   `storage.path` through the validated config writer. If any step fails, the copy is removed and the
   config is left untouched.
6. It resumes capture on the new folder. The search index follows on reload.
   **The old folder is kept**, and the notice gives its path so you can delete
   it after checking.

## 5. Settings UI (wireframe)

```
Workflow · team
( ) Workflow Builder steps — paid plans          [?]
(•) Built-in workflow — any plan, including Free [?]

┌ 1 Trigger ─────────────────────────────────── [?] ┐
│ Reactions [emoji picker, multi]  Match [any|all]  │
│ Who [anyone|owners] Owners [multi]  Channels [auto]│
└───────────────────────────────────────────────────┘
┌ 2 Archive · always on ─────────────────────── [?] ┐
│ Folder /…/ChatKeeper/team   [new path][Move archive]│
└───────────────────────────────────────────────────┘
┌ 3 Save thread file  [ ] on ────────────────── [?] ┐
│ Format [markdown]  Export folder [/…/Drive/…]     │
│ Subfolder [{channel}/{yyyy}-{mm}]                 │
└───────────────────────────────────────────────────┘
┌ 4 Notify  [ ] on ──────────────────────────── [?] ┐
│ Reaction [inbox_tray]   [ ] Reply in thread        │
└───────────────────────────────────────────────────┘
┌ 5 Delete from Slack  [ ] on (off by default) ─ [?] ┐
│ Undo window [10] min                               │
│ ✓ cleanup on ✓ owners ✓ approval :wastebasket: ✗ credential → Cleanup settings │
└───────────────────────────────────────────────────┘
[Save workflow]
Recent runs: thread · save · notify · delete · updated
```

Narrow screens stack the cards and put labels above inputs (the existing
`app.css` grid).

"?" keys come from the plugin's `ActionGuide.Help`, in the same shape as #44
and #46: `builtin.mode`, `builtin.trigger`, `builtin.archive`,
`builtin.save_file`, `builtin.notify`, `builtin.delete`.

## 6. Code map

- `pkg/pluginapi`:
  - `Workspace.Workflow` (`BuiltinWorkflow`): mode and step settings;
  - `Notifier`: an optional plugin extension, `Notify(ctx, ws, env, key, Notice)`.
- `internal/config`: parses and validates `workflow`.
- `internal/app.Manager.OnArchive`: a host hook after every archive save.
- `internal/web/builtin_workflow.go`: queue, worker, timer, run table,
  baseline and the steps. It shares `saveThreadFile` and
  `deleteArchivedThread` with `internal/web/actions.go` (#46), so both modes
  run the same code and the same gates.
- `internal/web/archive_move.go`: the safe archive move.
- `internal/plugins/slack`: `Notify` (`reactions.add`, `chat.postMessage`
  with `thread_ts`). The manifest adds `reactions:write`, which is optional
  and only needed for the notify reaction. It also provides the help topics.
