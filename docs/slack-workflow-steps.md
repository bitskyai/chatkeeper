# Slack Workflow Builder steps

<!-- Generated from internal/plugins/slack/workflow.go by TestWorkflowStepsDoc; do not edit. -->

ChatKeeper's built-in workflow (the **Workflow** page) works on every Slack plan and needs none of this. This page is for people who build their own workflows in Slack's Workflow Builder and want ChatKeeper to be steps inside them. Slack allows that on **paid plans** only.

Everything starts on **Settings** in ChatKeeper, at the **Slack Workflow Builder** card. It is one card, and it always says where you stand, why, and the one thing to do next.

## What the card says

| The card says | Why | What to do |
| --- | --- | --- |
| **Not available** | Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job. | **Open Workflow**. Nothing else is needed. |
| **Needs the App-Level Token** | Workflow Builder steps need the App-Level Token. | **Add it**. In Slack: your app → Basic Information → App-Level Tokens → Generate, with `connections:write`. |
| **Not connected** | Workflow Builder steps arrive over the live connection to Slack, and it is not open right now. ChatKeeper keeps trying. | Usually nothing. If it stays, **Check the App-Level Token**. |
| **Add the steps** | Your Slack app doesn't have ChatKeeper's steps yet. | **Update the app in Slack** (below). |
| **Almost ready** | Almost ready. Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here. | **Open Workflow Builder** and run a workflow that has a ChatKeeper step. |
| **● Ready** | Use ChatKeeper as steps inside your own Slack workflows. | Use it. **Run workflow steps** turns the steps off and on. |
| **Off** | You turned **Run workflow steps** off. A Slack workflow that uses a ChatKeeper step stops with a message saying so. | Turn it on again on the card. |

**Why a paid plan and a token are not "Ready".** Slack has no way to ask "does this app have these steps, and can they run?". The only proof Slack gives is the step actually running: it tells ChatKeeper about a run only when one of ChatKeeper's steps is used in a workflow. So the card says Ready after the first run and not before. A new version of ChatKeeper that changes the steps returns the card to **Add the steps** and shows only the lines that changed. A downgrade to Free, a removed token or a lost connection moves the card back to the matching state and says why.

## Set it up

1. In ChatKeeper open Settings and find the Slack Workflow Builder card. It says what is still missing: a paid Slack plan, the App-Level Token, or the steps in your Slack app.
2. Click Update the app in Slack. Open App Manifest, add the lines ChatKeeper shows (or replace everything with its version) and click Save Changes. Then Install App > Reinstall to your workspace > Allow.
3. Back in ChatKeeper click "I saved the changes and reinstalled". The card says Almost ready and ChatKeeper starts running steps.
4. In Slack open Agents & tools > Workflows > New (the builder opens at once). If the ChatKeeper steps are not listed after you reinstalled, reload the Slack tab. Choose a start event, for example "When an emoji reaction is used", and pick the emoji and channel.
5. Add a ChatKeeper step (search "ChatKeeper"). Set Message link to {} Insert a variable > Link to the message that was reacted to, and Person running the workflow to User who reacted to the message.
6. Click Finish Up, then Publish, and run it once. ChatKeeper sends the person who reacted a direct message with a Confirm button; the step waits until they click it, and ChatKeeper never shares or deletes anything before that. The first run is ChatKeeper's proof that the steps work: the card says Ready.
7. Chain more steps: every ChatKeeper output (Thread JSON, Thread Markdown, Title, Thread link, Message count, Archive link...) is a variable the next steps can insert.

| Start a workflow | Add a ChatKeeper step | Publish and run it once |
| --- | --- | --- |
| ![Start a workflow from an emoji reaction](../internal/plugins/slack/help/workflow_new.png) | ![Add a ChatKeeper step and set its message link](../internal/plugins/slack/help/workflow_add_step.png) | ![Publish and test](../internal/plugins/slack/help/workflow_publish.png) |

The pictures are illustrations, not screenshots of a real workspace.

### If a run fails

The commonest first mistake is a step without its message link. Slack then shows, and the card repeats:

> The step has no message link. In Slack, edit the step → Message link → {} Insert a variable → Link to the message that was reacted to.

If nothing arrives ten minutes after you updated the app, the card adds: "Nothing arrived yet. In Slack, check that the step is from ChatKeeper and the workflow is published." **Check the app again** reopens the update panel.

If Slack shows different tokens after you reinstall the app, paste them into ChatKeeper (**Replace tokens** on the panel). ChatKeeper never assumes they stayed the same.

## The steps

### Export thread

Archive the thread and return it as JSON, Markdown and text for the next steps (for example, create a file in cloud storage).

| | Name | What it is |
| --- | --- | --- |
| Input | Message link | Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set. |
| Input | Channel | Channel of the message. Not needed with a message link. |
| Input | Message | The message; a reply selects its whole thread. Not needed with a message link. |
| Input | Person running the workflow | Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it shares a private conversation or acts as an archive owner. |
| Input | Format | Which outputs to fill: all (default), json, markdown or text. Others stay empty, which keeps the step small. |
| Output | Thread JSON | The thread as JSON (schema chatkeeper.thread.v1): messages, authors, reactions, file details and links |
| Output | Thread Markdown | The thread as a Markdown document |
| Output | Thread text | The thread as plain text |
| Output | Title | First line of the thread |
| Output | Suggested file name | Date and title, safe for file names, without extension |
| Output | Message count | Messages in the archived thread |
| Output | Participants | People who wrote in the thread |
| Output | Thread link | Link to the original thread |
| Output | Channel | Channel of the thread |
| Output | Thread message | First message of the thread |
| Output | Archive link | Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper) |
| Output | Full JSON link | Link to the complete JSON in ChatKeeper, for threads too long for a workflow |
| Output | Truncated | True when the thread was too long and later messages were left out of the text outputs; the full thread is at the Full JSON link |

### Archive thread

Save the thread to the ChatKeeper archive now.

| | Name | What it is |
| --- | --- | --- |
| Input | Message link | Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set. |
| Input | Channel | Channel of the message. Not needed with a message link. |
| Input | Message | The message; a reply selects its whole thread. Not needed with a message link. |
| Input | Person running the workflow | Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it shares a private conversation or acts as an archive owner. |
| Output | Archive link | Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper) |
| Output | Archive id | workspace/channel/thread id of the archived thread |
| Output | Thread link | Link to the original thread |
| Output | Thread title | First line of the thread |
| Output | Message count | Messages in the archived thread |
| Output | JSON file | Path of the thread's JSON export on the computer or server running ChatKeeper |

### Save thread file

Archive the thread and save it as a file in ChatKeeper's export folder. Point that folder at a synced cloud folder (for example a desktop sync folder) to store threads there.

| | Name | What it is |
| --- | --- | --- |
| Input | Message link | Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set. |
| Input | Channel | Channel of the message. Not needed with a message link. |
| Input | Message | The message; a reply selects its whole thread. Not needed with a message link. |
| Input | Person running the workflow | Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it shares a private conversation or acts as an archive owner. |
| Input | Format | json (default), markdown or text |
| Input | Subfolder | Optional subfolder inside the export folder, for example a project name |
| Output | File path | Where the file was saved, on the computer or server running ChatKeeper |
| Output | File name | Name of the saved file |
| Output | File size | Size of the file in bytes |
| Output | Title | First line of the thread |
| Output | Message count | Messages in the archived thread |
| Output | Archive link | Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper) |

### Delete thread from Slack

Delete an archived, verified thread from the chat. Every ChatKeeper cleanup safety check applies.

| | Name | What it is |
| --- | --- | --- |
| Input | Message link | Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set. |
| Input | Channel | Channel of the message. Not needed with a message link. |
| Input | Message | The message; a reply selects its whole thread. Not needed with a message link. |
| Input (required) | Person running the workflow | Use the person who reacted or started the workflow. Must be a ChatKeeper cleanup owner: ChatKeeper sends them a confirmation and deletes only after they confirm. |
| Output | Status | deleted, or cleaned when it was already deleted |
| Output | Deleted messages | Messages deleted by this step |
| Output | Archive link | Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper) |

### Search archive

Search the ChatKeeper archive and return the top results as text and JSON.

| | Name | What it is |
| --- | --- | --- |
| Input (required) | Search for | Words to search for |
| Input | Maximum results | 1 to 20; default 5 |
| Input (required) | Person running the workflow | Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it returns results. |
| Output | Results | Top results, one per line, with links |
| Output | Results JSON | Top results as a JSON array of {title, snippet, channel, root_ts, archive_link} |
| Output | Result count | Number of results returned |

## Limits and safety

Workflow Builder steps need a paid Slack plan; on Enterprise Grid the app must be installed at the organization level. Steps run on this computer or server, so they only run while ChatKeeper is running and connected: Slack waits for a result and a step's token expires after 15 minutes, so run the workflow again if ChatKeeper was offline.

Text outputs are capped at 39,000 bytes so they fit in a Slack message; for longer threads, later messages are left out, Truncated is true, and the Full JSON link (or Save thread file) has everything.

Slack does not tell a step who ran the workflow (the Person input is whatever the workflow's builder chose), and guests can run workflows too. So ChatKeeper never trusts the Person alone: every step sends that person a direct message with a Confirm button and runs only when they click it within 10 minutes and are a member of the thread's channel, public or private. One click also approves that workflow run's other ChatKeeper steps in the same channel for 24 hours; Delete thread from Slack always asks again. Search only returns channels the confirming person is a member of. Waiting confirmations survive a ChatKeeper restart.

Delete thread from Slack keeps every safety check of the built-in workflow: Delete must be on in Workflow, the thread must already be saved and complete, and the saved first message must carry the reaction of someone who may delete (make the workflow's emoji your workflow's emoji).

The built-in workflow and Workflow Builder steps can both be on. A thread already handled by one is not handled twice.

## The lines ChatKeeper asks you to add

The update panel shows these as the lines to add to your app's App Manifest (and, on a later version, only the ones that changed). They are listed here for reference.

```yaml
# Under settings, add or change:
      - function_executed
  org_deploy_enabled: true
  function_runtime: remote
  interactivity:
    is_enabled: true
# At the end, add:
functions:
  export_thread:
    title: "Export thread"
    description: "Archive the thread and return it as JSON, Markdown and text for the next steps (for example, create a file in cloud storage)."
    input_parameters:
      message_link:
        type: string
        title: "Message link"
        description: "Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set."
      channel_id:
        type: slack#/types/channel_id
        title: "Channel"
        description: "Channel of the message. Not needed with a message link."
      message_ts:
        type: slack#/types/message_ts
        title: "Message"
        description: "The message; a reply selects its whole thread. Not needed with a message link."
      user_id:
        type: slack#/types/user_id
        title: "Person running the workflow"
        description: "Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it shares a private conversation or acts as an archive owner."
      format:
        type: string
        title: "Format"
        description: "Which outputs to fill: all (default), json, markdown or text. Others stay empty, which keeps the step small."
        enum:
          - "all"
          - "json"
          - "markdown"
          - "text"
    output_parameters:
      thread_json:
        type: string
        title: "Thread JSON"
        description: "The thread as JSON (schema chatkeeper.thread.v1): messages, authors, reactions, file details and links"
      thread_markdown:
        type: string
        title: "Thread Markdown"
        description: "The thread as a Markdown document"
      thread_text:
        type: string
        title: "Thread text"
        description: "The thread as plain text"
      title:
        type: string
        title: "Title"
        description: "First line of the thread"
        is_required: true
      file_name:
        type: string
        title: "Suggested file name"
        description: "Date and title, safe for file names, without extension"
        is_required: true
      message_count:
        type: integer
        title: "Message count"
        description: "Messages in the archived thread"
        is_required: true
      participants:
        type: array
        title: "Participants"
        description: "People who wrote in the thread"
        items:
          type: slack#/types/user_id
      permalink:
        type: string
        title: "Thread link"
        description: "Link to the original thread"
      channel_id:
        type: slack#/types/channel_id
        title: "Channel"
        description: "Channel of the thread"
        is_required: true
      root_ts:
        type: slack#/types/message_ts
        title: "Thread message"
        description: "First message of the thread"
        is_required: true
      archive_link:
        type: string
        title: "Archive link"
        description: "Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper)"
        is_required: true
      export_link:
        type: string
        title: "Full JSON link"
        description: "Link to the complete JSON in ChatKeeper, for threads too long for a workflow"
        is_required: true
      truncated:
        type: boolean
        title: "Truncated"
        description: "True when the thread was too long and later messages were left out of the text outputs; the full thread is at the Full JSON link"
        is_required: true
  archive_thread:
    title: "Archive thread"
    description: "Save the thread to the ChatKeeper archive now."
    input_parameters:
      message_link:
        type: string
        title: "Message link"
        description: "Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set."
      channel_id:
        type: slack#/types/channel_id
        title: "Channel"
        description: "Channel of the message. Not needed with a message link."
      message_ts:
        type: slack#/types/message_ts
        title: "Message"
        description: "The message; a reply selects its whole thread. Not needed with a message link."
      user_id:
        type: slack#/types/user_id
        title: "Person running the workflow"
        description: "Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it shares a private conversation or acts as an archive owner."
    output_parameters:
      archive_link:
        type: string
        title: "Archive link"
        description: "Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper)"
        is_required: true
      archive_id:
        type: string
        title: "Archive id"
        description: "workspace/channel/thread id of the archived thread"
        is_required: true
      thread_link:
        type: string
        title: "Thread link"
        description: "Link to the original thread"
      thread_title:
        type: string
        title: "Thread title"
        description: "First line of the thread"
      message_count:
        type: integer
        title: "Message count"
        description: "Messages in the archived thread"
        is_required: true
      json_path:
        type: string
        title: "JSON file"
        description: "Path of the thread's JSON export on the computer or server running ChatKeeper"
        is_required: true
  save_thread_file:
    title: "Save thread file"
    description: "Archive the thread and save it as a file in ChatKeeper's export folder. Point that folder at a synced cloud folder (for example a desktop sync folder) to store threads there."
    input_parameters:
      message_link:
        type: string
        title: "Message link"
        description: "Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set."
      channel_id:
        type: slack#/types/channel_id
        title: "Channel"
        description: "Channel of the message. Not needed with a message link."
      message_ts:
        type: slack#/types/message_ts
        title: "Message"
        description: "The message; a reply selects its whole thread. Not needed with a message link."
      user_id:
        type: slack#/types/user_id
        title: "Person running the workflow"
        description: "Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it shares a private conversation or acts as an archive owner."
      format:
        type: string
        title: "Format"
        description: "json (default), markdown or text"
        enum:
          - "json"
          - "markdown"
          - "text"
      folder:
        type: string
        title: "Subfolder"
        description: "Optional subfolder inside the export folder, for example a project name"
    output_parameters:
      file_path:
        type: string
        title: "File path"
        description: "Where the file was saved, on the computer or server running ChatKeeper"
        is_required: true
      file_name:
        type: string
        title: "File name"
        description: "Name of the saved file"
        is_required: true
      bytes:
        type: integer
        title: "File size"
        description: "Size of the file in bytes"
        is_required: true
      title:
        type: string
        title: "Title"
        description: "First line of the thread"
        is_required: true
      message_count:
        type: integer
        title: "Message count"
        description: "Messages in the archived thread"
        is_required: true
      archive_link:
        type: string
        title: "Archive link"
        description: "Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper)"
        is_required: true
  delete_thread:
    title: "Delete thread from Slack"
    description: "Delete an archived, verified thread from the chat. Every ChatKeeper cleanup safety check applies."
    input_parameters:
      message_link:
        type: string
        title: "Message link"
        description: "Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set."
      channel_id:
        type: slack#/types/channel_id
        title: "Channel"
        description: "Channel of the message. Not needed with a message link."
      message_ts:
        type: slack#/types/message_ts
        title: "Message"
        description: "The message; a reply selects its whole thread. Not needed with a message link."
      user_id:
        type: slack#/types/user_id
        title: "Person running the workflow"
        description: "Use the person who reacted or started the workflow. Must be a ChatKeeper cleanup owner: ChatKeeper sends them a confirmation and deletes only after they confirm."
        is_required: true
    output_parameters:
      status:
        type: string
        title: "Status"
        description: "deleted, or cleaned when it was already deleted"
        is_required: true
      deleted_count:
        type: integer
        title: "Deleted messages"
        description: "Messages deleted by this step"
        is_required: true
      archive_link:
        type: string
        title: "Archive link"
        description: "Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper)"
        is_required: true
  search_archive:
    title: "Search archive"
    description: "Search the ChatKeeper archive and return the top results as text and JSON."
    input_parameters:
      query:
        type: string
        title: "Search for"
        description: "Words to search for"
        is_required: true
      limit:
        type: integer
        title: "Maximum results"
        description: "1 to 20; default 5"
      user_id:
        type: slack#/types/user_id
        title: "Person running the workflow"
        description: "Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it returns results."
        is_required: true
    output_parameters:
      results_text:
        type: string
        title: "Results"
        description: "Top results, one per line, with links"
        is_required: true
      results_json:
        type: string
        title: "Results JSON"
        description: "Top results as a JSON array of {title, snippet, channel, root_ts, archive_link}"
        is_required: true
      result_count:
        type: integer
        title: "Result count"
        description: "Number of results returned"
        is_required: true
```
