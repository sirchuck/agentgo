# AgentGO r527 — Work Mode updates

Baseline: the supplied full r526 source. This patch implements AM-006, AM-007, and AM-008.

## Applying the patch

1. Close AgentGO and keep a backup of the current r526 installation/source.
2. Copy the contents of the patch's `agentgo/` folder over the matching AgentGO folder, preserving subdirectories.
3. Rebuild AgentGO with your usual build process, and include the updated template and new `assets/work-mode-status.mjs` asset in the installation.
4. Restart AgentGO and refresh the browser page.

The patch does not contain your configuration, model registry, project files, saved conversations, credentials, downloaded voice models, or runtime data. The Kokoro helper protocol is unchanged; installed voice assets remain usable.

## AM-006 — Recent history on refresh

Work Mode keeps chronological order with the newest messages at the bottom. A restored conversation initially renders its latest **40 messages** and opens at the latest reply. **Load older messages** reveals another 40 earlier messages while preserving the visible reading position.

When you are near the bottom, incoming replies remain in view. When you scroll back, new replies preserve your place and highlight **Jump to latest**. This also applies to the center conversation in Observer Review. Each tab keeps its own reading position while the page stays open; refreshing returns to the latest messages.

The full available message array is retained for saving, copying, editing, speech, and transcript export. Display paging does not change what is sent to an AI. The previous 80-message truncation is removed. Messages already discarded by an earlier revision cannot be reconstructed. The existing explicit 64 MiB checkpoint size limit is unchanged.

## AM-007 — Speech controls Kokoro's lifetime

**Speech enabled** now controls whether the installed Kokoro helper/model stays loaded.

- Unchecking it stops speech, cancels pending synthesis/startup/recovery work, and shuts down the owned helper to release its model memory.
- The saved off setting survives browser refreshes and AgentGO restarts. Changing modes, checking status, and changing voice settings do not turn speech back on.
- Checking it starts the installed helper in the background. The voice menu updates as loading completes.
- Rapid setting changes are sent in order; an older status response cannot undo a newer speech choice.

On a new Agentic Mode entry, when speech is enabled and Kokoro is installed, the app offers:

**Save RAM by disabling Kokoro voice?**  
Voice will stay off until you turn it back on.  
**Disable voice** / **Keep voice**

Disable voice changes the existing Speech enabled setting. Leaving Agentic Mode does not re-enable it. Pause, resume, and WAIT cycles do not repeat the entry prompt.

Kokoro unloads its process/model; its downloaded files stay on disk for the next explicit re-enable. The menu reports unloading if process termination has not yet been confirmed.

## AM-008 — Status window and session tokens

Hover over the bottom status line to open a styled information window **above the entire status bar**. Moving into the window keeps it open. Click the opening `(bytes / ~tokens / files)` statistics to pin it. A pinned window stays open until its top-right **×** is clicked. The existing MaxOutput and Memory click actions remain available.

The patch also corrects an existing narrow-window composer positioning rule so the opening statistics remain on screen at widths of 720 pixels and below. Where the card shares horizontal space with Emergency Stop, its scrollable body shortens to keep the header and **×** below that button.

The window includes:

- Current draft bytes and approximate tokens, with prompt, project file, temporary attachment, and memory breakdowns.
- Image compression, response mode, AgentGO styling, role context, and memory settings.
- Current activity, selected Builder/Observer models, and their output limits.
- Cumulative session input/uploaded and output/downloaded tokens, request counts, and the tracking start time.

Session totals prefer provider-reported usage. Estimated portions are labeled, genuine reported zeros remain zero, and unknown usage is shown as incomplete rather than silently treated as zero. Binary input estimates cover text only when a provider does not report media token usage. Repeated context counts again each time it is sent.

Accounting includes Work Mode Builder and Observer calls, including compatibility checks, repair/retry calls, Agentic Observer/calibration calls, desktop Observer calls, and correction drafting. The unsent draft estimate is separate from usage already recorded.

Totals are stored in the workspace's `.work-mode-usage.json`, containing counters and tracking identifiers/timestamps, not prompts, replies, or credentials. Refreshing, changing projects, reconnecting, and restarting the process preserve totals. The explicit application **Restart Session** action resets them. Reading the popup does not make an AI request or increment usage.

Tracking starts with r527; earlier usage cannot be recovered reliably from old estimates. These are token usage totals, not a provider billing or cost report.

## Verification and limits

- Linux build and Windows amd64 cross-build passed using Go 1.24 and the application's production dependencies.
- Targeted Kokoro lifecycle and session-usage tests passed, including race detection for rapid disable/re-enable, in-flight work, concurrent accounting, persistence, and session reset.
- Browser checks passed for conversation paging, tab and Observer Review reading positions, late layout changes, hover and pin behavior, preserved footer controls, and session usage display. An isolated running AgentGO instance also saved and reloaded 241 messages, initially rendered 40, preserved token-tracking identity, and exercised the combined interface.
- Development verification with updated test expectations still has **26 failing top-level tests**, exactly matching the untouched supplied r526 baseline. That comparison found **no newly failing tests**. Adapter and Kokoro IPC package tests passed.
- One existing dynamic error string now uses `errors.New(reason)` rather than `fmt.Errorf(reason)` so Go 1.24's format-string check accepts the intended plain error message.

Live Kokoro synthesis and the actual RAM reduction on Windows were not measured in this environment. Helper shutdown/startup and cancellation were verified with controlled lifecycle tests; the Windows binary was cross-built but not run. After installing, the practical Windows check is to load a voice, uncheck **Speech enabled**, confirm the owned Kokoro helper exits, then explicitly re-enable speech and confirm that it loads again.

This production-only patch excludes test files. Two unchanged tests in an existing r526 source checkout still require the former always-loaded behavior: `TestKokoroUnifiedVoiceSelectorA031` asserts the old residency tooltip, and `TestKokoroUnifiedVoiceLoadsInstalledKokoroRegardlessOfSpeechToggle` asserts startup even when speech is disabled. Those expectations conflict with the approved AM-007 change and need updating before they can pass with r527. The development verification above used the corrected expectations.
