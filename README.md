# FrostCandy AgentGO

<!-- agentgo-help-start -->
## NEED HELP?

Copy the line below into ChatGPT:

> **ChatGPT, I need help using AgentGO. Please read the AgentGO GitHub repository at [https://github.com/sirchuck/agentgo](https://github.com/sirchuck/agentgo), understand how the project works, and then help me with questions about its features and usage.**

Troubleshooting your installed copy? Zip your full AgentGO project and attach it to ChatGPT instead, so it can inspect the exact version you're running.

**You can ask things like:**

- How do I add my Claude model?
- How do I enter Work Mode?
- How do I use the Work Mode memory feature?
- How do I use Kokoro voice?
- How do I use DeadDrop?
- How do I use an API key environment variable instead of entering the API key directly?
- How do I add or reset a password in my config file?
<!-- agentgo-help-end -->

## Configuration and upgrades (r535+)

AgentGO ships **`config.example.json`** and **`models.example.json`** as public, credential-free templates. On **first startup only**, if an active configuration is missing, AgentGO creates `config.json` or `models.json` from its corresponding template. The default example binds to `127.0.0.1` on HTTP port `5226` and does not enable HTTPS; set the ports, certificate paths and optional password in your own active `config.json` if needed.

**When upgrading:** copy the updated application files and `.example.json` templates, **never replace your existing `config.json` or `models.json`**. New example settings are for reference; AgentGO applies supported runtime defaults to missing fields without resetting saved values. An invalid active configuration causes a startup error and is **not** automatically repaired or overwritten. Keep personal backups before making manual configuration changes.


AgentGO is a local multi-model AI workspace for **competitive prompting, human review, and selective merge**.

Instead of sending one prompt to one model and accepting whatever comes back, AgentGO lets you:

- send the same task to multiple AI builders
- keep each model's work in its own separate workspace
- review logs, outputs, imports, and file changes in one place
- merge only the changes you actually want into the active project's source of truth

That makes AgentGO useful for coding, drafting, experimentation, refactoring, and guided iteration where you want **control**, not blind overwrite.

---

## What the product does

At a high level, AgentGO combines five jobs into one interface:

1. **Prompt router** — send one task to whichever builder models are active.
2. **Project workspace manager** — keep a canonical project folder for the active project.
3. **Context picker** — choose exactly which project files the builders should see.
4. **Review surface** — inspect logs, generated changes, and merge candidates before accepting them.
5. **Merge tool** — move only approved changes into the active project's `projectwork` folder.

The result is a workflow where AI can move fast, but the human stays in charge.

---

## Core workflow

1. **Create or select a project** in Project Manager.
2. **Choose the AI models** you want active.
3. **Import or create files** inside the active project's workspace.
4. **Optionally include context files** from `projectwork`.
5. **Write a prompt** and click **Execute Prompt**.
6. **Let each builder model generate output** in its own model-specific workspace.
7. **Inspect logs and review merge-ready changes**.
8. **Merge only the files you want** into the active project's source of truth.

---

## Key concepts

### `projectwork` is the source of truth
For every active project, the canonical workspace lives in:

`/work/projects/<project-name>/projectwork`

That is the folder AgentGO treats as the main project state.

### Builder workspaces are separate
Each builder model works in its own model-specific project folder. A model can generate changes without directly overwriting the active project's `projectwork`.

### Merge is intentional
Nothing becomes the new truth until you review and merge it.

### Context is selective
You do not have to send the entire codebase every time. The **Include Context** flow lets you pick only the files that matter for the next run.

### Meta files guide behavior
Per-model context files such as **User**, **AI Builder**, and **AI Reviewer** help shape how a model should behave for the active project.

---

## Product walkthrough

### 1) AI Prompt Input

<table>
<tr>
<td width="54%" valign="top">
<img src="assets/readme/01-ai-prompt-input.png" alt="AI Prompt Input panel" />
</td>
<td valign="top">

The **AI Prompt Input** panel is where each run starts.

Use this area to describe the task you want the active builder models to perform. The main controls here are:

- **Prompt box** — where you describe the job
- **Include Context** — choose project files to send along with the prompt
- **Execute Prompt** — send the request to all active models

This panel is designed for one-to-many prompting: one task, multiple builders, separate outputs.

</td>
</tr>
</table>

### 2) AI Models

<table>
<tr>
<td valign="top">

The **AI Models** panel controls which builders participate.

Here you can:

- turn models on or off
- open model settings
- mark review-related state
- access model-specific actions such as merge and configuration
- add more models to the workspace

Think of this section as the roster for the current run. Only active models receive the next prompt.

</td>
<td width="54%" valign="top">
<img src="assets/readme/02-ai-models.png" alt="AI Models panel" />
</td>
</tr>
</table>

### 3) Logs & Output

<table>
<tr>
<td width="54%" valign="top">
<img src="assets/readme/03-logs-output.png" alt="Logs and Output panel" />
</td>
<td valign="top">

The **Logs & Output** panel gives you live visibility into what AgentGO is doing.

Use it to watch:

- request activity
- project selection and synchronization
- file and merge operations
- warnings and errors
- model execution flow

This area is especially useful when you are testing a new project setup or validating that imports, merges, and context steps happened in the order you expected.

</td>
</tr>
</table>

### 4) File Manager

<table>
<tr>
<td valign="top">

The **File Manager** is the main workspace browser.

From here you can:

- browse the `/work` tree
- see the current path
- move to **Up** or **Root**
- import files into the active project
- download the active project's `projectwork`
- identify the active project at a glance

At root level, **projects** is emphasized because that is where the canonical project workspaces live.

</td>
<td width="54%" valign="top">
<img src="assets/readme/04-file-manager-root.png" alt="File Manager root view" />
</td>
</tr>
</table>

### 5) README / NOTES drawer

<table>
<tr>
<td width="54%" valign="top">
<img src="assets/readme/05-knowledge-drawer-notes.png" alt="Knowledge drawer showing Notes" />
</td>
<td valign="top">

The **knowledge drawer** provides two quick-reference spaces:

- **README** — product-facing reference material
- **NOTES** — quick, auto-saved working notes

Only one view is shown at a time. Use NOTES for local reminders, ideas, and scratchpad thinking while you work through a session.

</td>
</tr>
</table>

### 6) AgentGO Templates / role setup

<table>
<tr>
<td valign="top">

The **AgentGO Templates** area helps you prepare structured context for a model.

From this modal you can:

- ask AgentGO to generate AI role ideas
- choose a role and move it into the form
- set or refine the user's intended AI behavior for the current model
- chat with the selected model while staying inside the project setup flow

This is where AgentGO starts becoming more than a prompt launcher. It becomes a guided role-and-context editor for project-specific model behavior.

</td>
<td width="54%" valign="top">
<img src="assets/readme/06-agentgo-templates.png" alt="AgentGO Templates modal" />
</td>
</tr>
</table>

### 7) Project Manager

<table>
<tr>
<td width="54%" valign="top">
<img src="assets/readme/07-project-manager.png" alt="Project Manager modal" />
</td>
<td valign="top">

The **Project Manager** is where you create, select, and remove projects.

When you create a project you can define limits such as:

- max files
- max size in KB
- max payload in KB

Once selected, the project becomes the active target for imports, execution context, and merge destination.

</td>
</tr>
</table>

### 8) Import into Project

<table>
<tr>
<td valign="top">

The **Import into Project** modal supports multiple ways to bring material into the active project's `projectwork`.

Current import options include:

- **Upload File or ZIP**
- **Import Git Repository**
- **Import Web Resource**

This makes it easy to seed a project from existing local files, a repo snapshot, or a single fetched web resource before handing the work to the builder models.

</td>
<td width="54%" valign="top">
<img src="assets/readme/08-import-into-project.png" alt="Import into Project modal" />
</td>
</tr>
</table>

### 9) Merge Review

<table>
<tr>
<td width="54%" valign="top">
<img src="assets/readme/09-merge-review.png" alt="Merge Review modal" />
</td>
<td valign="top">

The **Merge Review** modal is where AgentGO becomes a controlled human-in-the-loop system.

Use this screen to:

- inspect changed files
- select or deselect candidates
- preview individual changes
- discard bad changes
- merge only the approved set

This is the core safety feature of the product. Builders can move quickly, but the user decides what becomes part of the project.

</td>
</tr>
</table>

### 10) Include Context

<table>
<tr>
<td valign="top">

The **Include Context** modal lets you choose exactly which files from the active project's `projectwork` should be sent along with the next prompt.

That helps you:

- reduce unnecessary token usage
- focus the builders on the right files
- avoid sending the whole project when only one or two files matter

This is one of the most important controls in AgentGO because it keeps the workflow efficient and targeted.

</td>
<td width="54%" valign="top">
<img src="assets/readme/10-include-context.png" alt="Include Context modal" />
</td>
</tr>
</table>

---

## Local neural speech (Kokoro)

AgentGO supports Kokoro as its local neural voice companion. Official AgentGO release packages may include the tested Kokoro runtime/model assets, while GitHub/source builds can run without Kokoro and fall back to the browser/system speech engine. AgentGO never downloads Kokoro automatically.

For a manual source-build installation, place the model at `assets/kokoro/model.onnx`, voice files under `assets/kokoro/voices/`, and compile AgentGO's native helper from `cmd/kokoro-helper/` into the current platform folder under `assets/kokoro/runtime/<os>-<arch>/`, then restart AgentGO. A generic helper directly under `assets/kokoro/runtime/` is also accepted for single-platform packages. See `assets/kokoro/Kokoro.md` for the exact filesystem contract, helper build example, and model details.

The known full-quality target is `onnx-community/Kokoro-82M-v1.0-ONNX-timestamped` FP32 `onnx/model.onnx` (installed as `assets/kokoro/model.onnx`), SHA-256 `651ea8291843a92276a4a003581a215cb07d15e47dde6fcfb1b768f9a1682054`. The timestamp-enabled graph's predicted-duration output is used for exact source-text highlighting when available; AgentGO safely falls back to chunk/sentence highlighting when exact timing is unavailable. The checksum documents the selected file; AgentGO does not enforce it at runtime, and developers may substitute another compatible Kokoro ONNX variant.

---

## FAQ

### What is AgentGO in one sentence?
AgentGO is a local multi-model AI workspace where several builders can work on the same task, while you keep control over context, review, and merge.

### What is `projectwork`?
`projectwork` is the canonical workspace for the active project. It is the main source of truth that imports, context selection, and merges revolve around.

### Do builders write directly into `projectwork`?
No. Builder models work in their own model-specific workspaces. Their output only becomes canonical after you approve and merge it.

### Why is Merge Review important?
Merge Review is what keeps the workflow safe. You can inspect candidate files before they become part of the active project.

### What does Include Context do?
It lets you choose which files from the active project's `projectwork` are sent with the next prompt, so you can keep prompts focused and reduce waste.

### Why do I see `projects` and model folders at root?
The File Manager can browse broadly inside `/work`. The `projects` folder contains canonical project workspaces, while model folders represent model-specific working areas.

### What is the difference between User, AI Builder, and AI Reviewer meta files?
These files shape how a model behaves in the active project:

- **User** — user-facing intent, role, or instructions
- **AI Builder** — builder-oriented working context
- **AI Reviewer** — reviewer-oriented evaluation context

### What happens when I merge?
Approved files are copied into the active project's `projectwork`, which becomes the new source of truth for the next round.

### Can I import an existing codebase?
Yes. You can upload a file or ZIP, import from a Git repository, or fetch a single web resource into the active project.

### Is AgentGO only for code?
No. The same workflow also works for structured writing, documentation, prompts, role design, and other file-based projects where multiple AI candidates are useful.

---

## Why this workflow matters

A lot of AI tools are optimized for quick answers. AgentGO is optimized for **iterative project work**.

It is built for situations where you want:

- multiple candidate solutions
- isolated model workspaces
- explicit context control
- visible logs and operations
- human approval before merge

That combination makes AgentGO feel closer to a real working environment than a single chat box.


## Windows desktop automation — Phase 9 (r510)

Desktop Control remains off by default and requires a verified local vision-capable Ollama Observer. The Windows engine uses per-monitor-v2 DPI awareness and physical coordinates. The layout fingerprint includes monitor identities, placement, dimensions, and reported scale. Coordinates in monitor gaps are rejected. A stale layout requires a fresh screenshot.

A single read-only `desktop_sequence` screenshot with `layout_id: "auto"` accepts `monitor` (0 = combined desktop), pixel `x`/`y` and `region_width`/`region_height`, `zoom` (1–4), `plain_screenshot`, and `inspect_accessibility`. The returned viewport supplies the physical origin and magnification; convert image pixels back to physical coordinates before dispatching input. Capture is bounded to 16,384 pixels per dimension, 32 Mi pixels and a 10 MiB PNG; use a smaller region or monitor if a read-only request exceeds the limit. Supervised input currently requires the combined virtual desktop to fit those bounds.

Windows accessibility metadata is read-only, bounded and best effort. Custom controls, elevated applications and some providers may not expose useful metadata; password fields and editable values are not inspected. Window identity, foreground/focused control, target and prior-target process status supplement screenshot evidence. Stale focus, closed or unresponsive targets stop or replan; a missing process is not necessarily a crash. Recovery never blindly repeats an uncertain action, dismisses unexpected dialogs, or restarts an application. Disconnected/locked/secure desktops require intervention. Existing R-007 checks, UAC protections, local Observer decisions, Emergency Stop and timeout rules remain active.

### Live acceptance checklist (Windows host)

These are live checks, not claims that Windows/Ollama/FrostAngel have already been exercised.

1. Apply the r510 patch on r509, rebuild with the normal Go/SQLite dependencies, launch, and confirm the displayed revision is r510. Verify Desktop Control remains off until explicitly enabled; try a text-only Observer and verify it cannot enable control. Select the vision-capable local Observer and enable Desktop Control.
2. In Desktop Status, check monitor IDs, physical sizes, arrangement and scale against Windows Display Settings. Ask for a combined screenshot, one individual monitor, and a magnified region. Verify the reported origin/zoom corresponds to the actual screen. With two differently scaled or arranged monitors, verify normalized and pixel coordinates on both.
3. With a disposable test app, ask AgentGO to focus, type into a harmless form, click a button, and resize the window; request accessibility metadata. Check that visible results are independently verified. Deliberately change focus during review or close the target app, then verify the remaining instructions do not execute against a replacement window. Confirm a new plan uses a fresh observation rather than replaying uncertain input.
4. Test a delayed operation, Emergency Stop, and interruption/reconnection. Verify WAIT does not repeat the initiating action, stopped/uncertain input is not replayed, and a changed monitor arrangement invalidates the old layout. If testing elevation, use a benign Windows operation requiring UAC and personally handle the prompt; do not ask the agent to approve it.
5. Use the dedicated Windows host to launch FrostAngel, inspect its overlay, exercise its GUI, and request a report of expected vs. observed results. Check the project logs and API usage: routine Observer screenshots should remain local, with Builder receiving consolidated final/replanning evidence. Audio verification is deferred.


## r511 — Agentic settings and security refinements

- Work Mode can be opened without an active Builder. Ordinary Work Mode prompts still require exactly one active Builder; Agentic Mode uses its saved Builder and local Ollama Observer selections. If no saved selection exists, a single eligible active model is preselected when available. Save the project settings before enabling Agentic access.
- Observer Permissions and Project Notifications return to Project Setup & Runtime, retaining its unsaved fields. Long Agentic forms use responsive columns and independently scrollable content with fixed action bars.
- **Password configuration:** `"password": "AGENTGOPASS"` or `"password": "env:AGENTGOPASS"` requires the corresponding nonempty host environment variable. Missing or empty variables block access; they never become literal passwords. All unprefixed nonempty passwords are treated as environment references (including legacy configurations). For a literal password, use `"password": "literal:YourActualPassword"` (the prefix is not part of the password). An explicitly empty `password` continues to disable password protection. Restart after correcting host configuration.
- Certificate generation no longer changes configuration by itself. Choose Yes to configure a validated certificate/key pair and HTTPS port (default 5227 when available as a configuration choice, or retain the existing port). No leaves the config untouched. Restart AgentGO to activate the listener and trust the public certificate on your device. Port availability is ultimately determined on restart.
- OpenAI Responses image tools are offered to compatible configurations with automatic tool choice, not forced by prompt keywords. The requested text/JSON format and token limit remain intact. Dedicated image-only endpoint support (including the Flare investigation) is not part of r511.
