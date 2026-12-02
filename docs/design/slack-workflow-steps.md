# ChatKeeper steps in Slack Workflow Builder

Status: implemented on `feat/slack-workflow-steps`. New installs have `workflow_steps: true` (Run workflow steps, beside the rule); add the app token and use the workflow manifest.

ChatKeeper provides its actions as **custom steps**. You can chain them in
Workflow Builder with any other app's steps. Each step has typed outputs, and
later steps (Google Sheets, Send a message, Notion and so on) insert them as
variables.

## 1. Research (verified November 2026)

| Question | Answer | Source |
|---|---|---|
| Can it run over Socket Mode with no public URL? | **Yes, in practice.** Slack's own Bolt tutorial sets `socket_mode_enabled: true`, `org_deploy_enabled: true` and `function_runtime: remote`, and subscribes to the bot event `function_executed`. No page says it outright. | https://docs.slack.dev/tools/bolt-js/tutorials/random-fact-generator, https://docs.slack.dev/workflows/workflow-steps |
| Manifest | Use `function_runtime: remote` for self-hosted apps. `org_deploy_enabled` "Must be `true` if the manifest includes functions". A `callback_id` can be up to 100 characters, a title up to 255, and a manifest can declare up to 250 functions. Each function's `input_parameters` and `output_parameters` are a map from parameter name to its definition, with `is_required: true` on required ones; `apps.manifest.validate` rejects the coded-SDK `{properties, required}` shape ("missing required field: type" at `.../input_parameters/properties`, verified November 2026). | https://docs.slack.dev/reference/app-manifest |
| Scopes | None are needed. `function_executed`, `functions.completeSuccess` and `functions.completeError` all say "No scopes required". | https://docs.slack.dev/reference/events/function_executed, https://docs.slack.dev/reference/methods/functions.completeSuccess |
| Plan | You need a **paid plan**: "you cannot: Develop custom workflow steps using a Free plan". Workflows themselves are "available on paid plans". Slack doesn't say which paid tiers. On Enterprise Grid the app must be installed at org level. In a standalone workspace it installs there and is used there. | https://docs.slack.dev/workflows/workflow-steps, https://slack.com/help/articles/17542172840595 |
| Event and completion | The event carries `function_execution_id` (`Fx…`), `inputs`, `bot_access_token` (`xwfp-`) and `workflow_execution_id`. `functions.completeSuccess` takes `function_execution_id` and `outputs`. `functions.completeError` takes `function_execution_id` and `error`; the error text is shown to the user. | https://docs.slack.dev/reference/events/function_executed, https://docs.slack.dev/reference/methods/functions.completeError |
| Timeouts / offline | The envelope must be acked within about 3 s. Slack documents no deadline for remote steps, but the workflow token "expire[s] … 15 minutes after being issued", which effectively limits a step to 15 minutes. If ChatKeeper is offline, the step stays in progress and the workflow must be run again. | https://docs.slack.dev/authentication/tokens, https://docs.slack.dev/tools/bolt-js/concepts/custom-steps |
| Parameter types | Available: `string`, `integer`, `number`, `boolean`, `array` (items can be `user_id`, `channel_id`, `string` and others), and the Slack types `channel_id`, `user_id`, `timestamp`, `message_ts`, `message_context`, `rich_text`, `file_id`, and more. **`object` is "not supported within Workflow Builder"**, so JSON travels as a string. Strings can set `enum`, `minLength` and `maxLength`. | https://docs.slack.dev/reference/types/array-type, https://docs.slack.dev/reference/types/object-type, https://docs.slack.dev/reference/types/string-type |
| Output size | **Not documented** for step strings or the payload. Slack messages are truncated above 40,000 characters (`text`), so ChatKeeper caps each text output at **39,000 bytes**. That way any output fits in "Send a message". | https://docs.slack.dev/reference/methods/chat.postMessage |
| Emoji trigger outputs | The Help Center does not list the no-code trigger's variables. The coded `reaction_added` trigger has `channel_id`, `message_ts`, `message_link`, `message_context`, `user_id` (the person who reacted), `item_user` and `parent_message_link`. Our inputs accept a message link, or a channel plus a message. | https://docs.slack.dev/tools/deno-slack-sdk/guides/creating-event-triggers |
| Can the app create workflows or triggers? | **No.** "you cannot… Bring entire coded workflows into Workflow Builder—you can only bring in custom functions". `workflows.triggers.*` works only for coded (Deno) workflows. People build workflows by clicking through Workflow Builder. | https://docs.slack.dev/workflows/workflow-steps |
| Google Sheets | Its steps are **Add / Select / Update / Delete a spreadsheet row**. Add row takes a spreadsheet, a sheet and a value per column, and string variables can go in any column. | https://slack.com/apps/A01AWGA48G6-google-sheets-for-workflow-builder, https://docs.slack.dev/tools/deno-slack-sdk/reference/connector-functions/google.sheets/add_spreadsheet_row |
| Google Drive | **No Workflow Builder connector step creates a Drive file with content.** The connector catalogue has no Drive or Docs entry, and the Google Drive Slack app creates files from a slash command, not a step. | https://docs.slack.dev/tools/deno-slack-sdk/reference/connector-functions, https://slack.com/help/articles/205875058 |
| Other storage | Notion `create_page` takes `page_title`, `parent_page_id` and `content` (rich_text). OneDrive `create_file` takes only a name and type, with no content. Dropbox and Box only copy, move or create folders. | https://docs.slack.dev/tools/deno-slack-sdk/reference/connector-functions |

**Consequence for Google Drive:** there are two ways to get a thread into Drive:

1. **Save thread file.** This step writes JSON, Markdown or text into ChatKeeper's export folder. Point that folder (Settings > Advanced > Export folder) at a Google Drive for desktop folder and Drive syncs it.
2. **Export thread + a third-party step.** Pass the `thread_json` or `thread_markdown` string to a Zapier, Make or webhook step, or to Notion "Create a page". Slack doesn't document a size limit for those inputs, so our 39,000-byte cap applies.

## 2. Architecture

- **Core stays platform-neutral.** The architecture test enforces this.
  - `pkg/pluginapi/actions.go` defines `ActionSpec` (typed inputs and outputs), `ActionRequest`, `ActionResult` and `ActionDispatcher`.
  - `internal/export` builds the export document from a verified snapshot, renders it as JSON, Markdown or text, and fits it to a size limit.
  - `internal/web/actions.go` runs the actions. It applies the archive and cleanup gates, writes files and logs to `cleanup_runs`.
- **The Slack plugin maps each action to a manifest `function`.** The `callback_id` is the action id. Types map as follows:

  | ChatKeeper type | Slack type |
  |---|---|
  | text | `string` (`enum` for choices) |
  | link | `string` |
  | channel | `channel_id` |
  | message | `message_ts` |
  | user | `user_id` |
  | users | `array` of `user_id` |
  | count | `integer` |
  | flag | `boolean` |

- **Runtime flow:**
  1. Slack sends `function_executed` over Socket Mode.
  2. The plugin parses the inputs, resolves a reply to its thread root, sets `OutputLimit = 39000` and dispatches the request.
  3. The host runs the action on its own goroutine, with a 10-minute timeout that stays under the token's 15.
  4. The host calls `functions.completeSuccess` or `functions.completeError` with the `xwfp-` token.
  5. If steps are off, every step answers with an error ("turned off"). It never stays silent.

## 3. Steps

All thread steps take the same inputs:

- **Message link**, or **Channel** + **Message**. A reply selects its whole thread.
- **Person running the workflow**.

Archive-type steps check the workspace's archive owners when trigger `who: owner` is set. They archive the thread now (the step is the trigger) and keep the channel boundary.

### Who ran the step (trust model)

Slack's `function_executed` event does not say who ran the workflow. Its fields are `function`, `inputs`, `function_execution_id`, `workflow_execution_id`, `event_ts` and `bot_access_token` ([function_executed](https://docs.slack.dev/reference/events/function_executed)). The Person input is whatever the workflow's builder mapped into it, and interactivity inputs are not available to custom steps in Workflow Builder. So ChatKeeper treats Person only as *whom to ask*. The one Slack-attested identity is the `user` of a `block_actions` interaction ([block_actions payload](https://docs.slack.dev/reference/interaction-payloads/block_actions-payload)), delivered over the app's authenticated Socket Mode connection.

- **Asking for confirmation.** When a step needs a real person, ChatKeeper sends the Person a direct message with **Confirm** (or **Delete thread**) and **Cancel**, and the step stays open. The step runs only when that same person clicks a button in that message within 10 minutes; the step's token is valid for 15. Clicks by anyone else, on another message, or on a used or expired button do nothing. A message that cannot be sent, a cancel or a timeout fails the step. Nothing is deleted or shared in any of these cases.
- **What needs confirmation: every step.** Decision (PR #46 review): Slack documents that guests can run workflows: "By default, all Full Members can create workflows, and members and guests can use them" ([Guide to Slack Workflow Builder](https://slack.com/help/articles/360035692513-Guide-to-Slack-Workflow-Builder)), and "A guest can only run workflows they have permission to use" ([Understand guest roles](https://slack.com/help/articles/202518103-Understand-guest-roles-in-Slack)). Only external Slack Connect people are kept out of workflows with custom steps ([workflow steps](https://docs.slack.dev/workflows/workflow-steps)). So "the channel is public" does not prove that whoever ran the workflow may read it (a guest could pass any message link), and ChatKeeper does not skip confirmation for public, unshared channels. Every Export, Archive, Save and Search step asks the Person to confirm, and the person who confirms must be a member of the thread's channel, public or private (`conversations.members`, cached for 2 minutes, and read again without the cache, together with the current settings, right before a step returns content or deletes). Delete also requires a cleanup owner. Owner-only archiving (`who: owner`) requires the confirmer to be an archive owner.
- **One click, cached.** A confirmation for a step other than Delete is remembered for 24 hours per (workflow, person, channel; search has its own scope), so the workflow's later ChatKeeper steps do not ask again. Slack's `function_executed` carries `workflow_execution_id` but no workflow id, so "workflow" is the workflow run: an approval never carries over to another workflow, or to a new run of the same one. Approvals live in memory; Delete always asks.
- **Restarts.** Waiting confirmations are saved (no tokens) to `state/plugins/<workspace>/workflow-pending.json` in ChatKeeper's home folder, mode `0600`, replaced atomically: execution id, step kind and inputs, thread, person, deadline and the confirmation message. On start ChatKeeper reloads them *before it reads any Socket Mode event*, merging under the same lock every save takes, so a step that arrives right after a restart cannot overwrite a record that was not loaded yet. Live ones get their timer back and their buttons keep working. Expired ones (or ones whose message was never sent) fail their step and the message is changed to say it expired.
- **Step token across restarts.** Slack's `functions.completeSuccess` and `functions.completeError` pages list no token type ("No scopes required"; [completeSuccess](https://docs.slack.dev/reference/methods/functions.completeSuccess), [completeError](https://docs.slack.dev/reference/methods/functions.completeError)). Workflow tokens "are a subset of bot tokens" and "expire either 15 minutes after being issued, or when a function step is completed successfully or returns an error" ([Tokens: workflow tokens](https://docs.slack.dev/authentication/tokens)). Bolt completes steps with the function-scoped token ([Bolt custom steps](https://docs.slack.dev/tools/bolt-js/concepts/custom-steps)). The docs never say the bot token works, so ChatKeeper does not rely on it. While a step waits, its `xwfp-` token is sealed (AES-GCM, key derived from the bot token, bound to the execution id) and stored in the credential store (keychain on desktop, otherwise the private `secrets.env`) under `CHATKEEPER_VAULT_<workspace hash>_wftoken_<nonce>`. It never goes in the state folder. The entry is deleted as soon as the step leaves the waiting list (click, cancel, expiry or a failed message). The 10-minute confirmation window keeps a recovered token inside its 15 minutes. If the entry is missing, or Slack rejects a workflow token as expired or of the wrong type, the completion is retried once with the bot token.
- **Clicks.** Confirm and Cancel clicks do not use the step workers. The Socket Mode reader checks a click against the waiting list in memory and queues at most one click per waiting confirmation, on a queue sized for the 64 waiting confirmations with its own workers. An acknowledged click is never dropped, even when every step worker is busy.
- **Search.** It returns only captured channels the confirmed person is a member of. If membership is unknown, the step fails.
- **Manifest.** Interactivity must be on for the buttons; the workflow manifest sets `settings.interactivity.is_enabled`. Socket Mode needs no request URL.

| Step | Extra inputs | Outputs |
|---|---|---|
| **Export thread** | `format`: all, json, markdown or text | `thread_json` (schema `chatkeeper.thread.v1`), `thread_markdown`, `thread_text`, `title`, `file_name`, `message_count`, `participants` (user ids), `permalink`, `channel_id`, `root_ts`, `archive_link`, `export_link` (full JSON), `truncated` |
| **Save thread file** | `format`: json, markdown or text; `folder` (optional subfolder) | `file_path`, `file_name`, `bytes`, `title`, `message_count`, `archive_link` |
| **Archive thread** | — | `archive_link`, `archive_id`, `thread_link`, `thread_title`, `message_count`, `json_path` |
| **Delete thread from Slack** | Person (required) | `status` (deleted or cleaned), `deleted_count`, `archive_link` |
| **Search archive** | `query`, `limit` (1–20), `user_id` (Person; the confirmer) | `results_text`, `results_json`, `result_count` |

How the steps behave:

- **Truncation.** When a rendering exceeds the limit, later messages are dropped (the root is always kept) and the renderer adds a "N more messages were left out" note. The JSON stays valid, with `truncated: true` and `omitted_messages`. A huge root first has its metadata lists (participants, files, gaps, reactions) cut, with `omitted_participants`, `omitted_files`, `omitted_gaps` and `omitted_reactions` counts; then its texts are shortened. A JSON output is never cut mid-document: if not even a minimal document fits, it is left empty. The full export is at `export_link`, which is `…/view/<ws>/<channel>/<root>/export.json` (also `export.md` and `export.txt`). It needs a signed-in ChatKeeper browser session, so it is for people, not for other apps.
- **Delete gates.** Every cleanup gate still applies:
  - cleanup is enabled;
  - the step's Person is a cleanup owner, and that person confirms with the Delete button;
  - the person who confirms is a member of the thread's channel, public or private;
  - the thread is archived and complete;
  - the owner's delete-approval reaction is on the archived root;
  - capture is suspended during the delete;
  - the delete is bound to the preview.

  Setting a different Person in the step only changes who gets the confirmation; it never authorizes anything.
- **Files.** Save thread file writes through an `os.Root` opened on the export folder, so a symlink in a parent folder or at the file name cannot redirect the write outside it. It writes a temporary file created exclusively (`O_EXCL`, `O_NOFOLLOW`, mode `0600`) with a random name in the same folder, then renames it into place. The subfolder name is also sanitised.
- **Load.** The Socket Mode reader acknowledges every envelope and hands steps to a bounded pool (8 per connection), so it never waits on Slack API calls. ChatKeeper runs at most 4 steps at once. Any beyond that fail at once with "busy, retry the workflow" instead of queueing without limit. A step that arrives while the connection's pool is full is acknowledged and always answered with `functions.completeError` ("ChatKeeper is busy; retry"): the reader only appends it to a bounded queue (4,096) drained by two sender goroutines, so a slow Slack API never blocks the reader.
- **Steps during a delete.** A delete suspends capture, which closes capture's Socket Mode connection. Slack fails a step it cannot deliver with its own "Function failed to execute", and ChatKeeper never sees it. So a workspace that runs steps hands over make-before-break: before capture is stopped, a second connection that takes only steps and confirmation clicks (`ListenActions`) is opened, and capture stops only once Slack has said hello on it; after the delete it stays until capture's own connection has said hello again (at the latest two minutes later). One connection is always open. If the step connection does not open within 15 seconds while capture's is open, the delete is not started and is tried again later. The step connection reads nothing for capture; reactions it receives are found by capture's full check when it returns. A step that arrives on it is treated like one already running when the delete started: it waits up to 45 seconds for capture and then passes every check again.

The JSON schema is in `docs/schemas/thread-export-v1.json`. Golden tests in `internal/export/testdata` pin the three renderings, and a test checks every emitted field against the schema.

## 4. Example workflows (exact clicks)

Do this once first:

1. Open **Settings > Integrations**, check **Run workflow steps**, then **Save**.
2. Open api.slack.com/apps > ChatKeeper > **App Manifest**, paste the manifest from that page, then **Save Changes**. If Slack asks, choose **Reinstall to Workspace**.
3. Make sure Socket Mode is on (an app-level token is set).

### (1) :tv: → Export thread (markdown) → Google Drive

1. Slack **Tools > Workflows > New > Build Workflow > Choose an event > When an emoji reaction is used**. Pick the captured channel and **:tv:**, then **Save**.
2. **Add steps** > search **ChatKeeper** > **Save thread file**. For **Message link**, choose **{} Insert a variable > Link to the message that was reacted to**. For **Person running the workflow**, choose **User who reacted to the message**. Set **Format** = `markdown` and **Subfolder** = `slack`, then **Save**.
3. In ChatKeeper **Settings > Advanced**, set **Export folder** to your Google Drive for desktop folder, for example `/Users/you/Google Drive/My Drive/ChatKeeper`. The `.md` file appears in Drive.
4. Alternative without a sync folder: use **Export thread** with **Format** = `markdown`, then a Zapier, Make or Notion **Create a page** step whose content is **{} ChatKeeper > Thread Markdown** and whose title is **Title**.
5. Optional: **Send a message to a channel** with "Saved {File name}: {Archive link}". Then **Publish**.

### (2) :wastebasket: → Export thread (json) → save → Delete thread from Slack

1. Trigger: **When an emoji reaction is used**, **:wastebasket:**. If the workspace has a separate delete-approval reaction, Rules lists it under **Older settings in effect**.
2. **ChatKeeper > Save thread file**: Message link = trigger's link, Person = person who reacted, **Format** = `json`. Alternatively, use **Export thread** with **Format** = `json` and pass **Thread JSON** to a storage step.
3. **ChatKeeper > Delete thread from Slack**: same Message link and Person. It runs only after the earlier steps succeed, so a failed save stops the workflow before anything is deleted.
4. Optional: **Send a message** to the person: "Deleted {Deleted messages} messages; archive: {Archive link}". Then **Publish**.

### (3) → Google Sheets: add a row

1. After any **Export thread** step, **Add steps > Google Sheets > Add a spreadsheet row**. Connect the Google account, then choose the spreadsheet and sheet.
2. Map the columns to ChatKeeper variables: A = **Title**, B = **Thread link**, C = **Message count**, D = **Archive link**, E = **Truncated**. Then **Save** and **Publish**.

## 5. "?" help keys (Slack side)

These are text now. Annotated images are added once `feat/guided-slack-help` lands. They use the same shape: key → title, steps, image, alt.

- `workflow.enable_steps`: add the steps to the app manifest and reinstall.
- `workflow.new_workflow`: start a workflow from an emoji reaction.
- `workflow.add_step`: add a ChatKeeper step and map the trigger variables.
- `workflow.use_outputs`: insert ChatKeeper outputs into the next step.
- `workflow.publish`: publish and read the workflow's activity.

## 6. Limits and open points

- Workflow Builder steps never run on the Free plan.
- Output strings are capped by us at 39,000 bytes. Slack documents no limit for step strings.
- Archive links point to the computer or server running ChatKeeper. A desktop link only opens on that machine.
- The no-code emoji trigger's variables, as Workflow Builder labels them (checked live, November 2026): *Link to the message that was reacted to*, *Link to the parent message*, *Reference to the message that was reacted to*, *API timestamp of the reacted message*, *The channel where the reacted message is in*, *The reaction used*, *User who reacted to the message*, *User who sent the message that was reacted to*, *Time when the reacted message was sent*, *Time when workflow started*.
- Workflow Builder does not show the `message_ts` (**Message**) input on the step form; use **Message link**.
