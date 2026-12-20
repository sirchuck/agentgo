# AgentGO r532 — Output-limit protection and scoped Cancel Request

**Baseline:** r531. **Revision:** r532. Changed/new production files only; personal configuration, model settings, projectwork files, database files and runtimes are untouched.

## AM-015 — explicit provider output-limit protection

- When a provider response explicitly reports `status: "incomplete"` and `incomplete_details.reason: "max_output_tokens"`, stop response processing rather than calling the AI JSON repair pass or retrying automatically.
- Apply the guard to normal Work Mode, Observer Review Worker and Observer calls, and Agentic Builder responses.
- Show a clear failure, retain sanitized original provider response/diagnostics, and finalize the Work Mode request without applying incomplete file operations or model-produced state.
- This guard does not guess about other kinds of truncation or attempt to repair the payload. Output-limit tokens already generated may still be billed.

## AM-016 — Cancel Request

- Add a **Cancel Request** button immediately after the active project name in the top Work Mode header.
- Show it only when the server confirms an active, explicitly tracked request with a cancellation mechanism. Supported text/image transport adapters use cancelable Go HTTP request contexts; unsupported/unknown adapters do not show the button.
- The existing AgentGO confirmation modal now says **Cancel AI Request?** and has **Keep Waiting** and **Cancel Request** buttons. It explains best-effort cancellation, upstream API limitations and billing for already-processed tokens.
- The server checks the exact project + execution ID, preventing a stale click from canceling a newer request. Cancellation terminates the registered request context(s) only: no model deactivation, Emergency Stop reset, project files deletion, or conversation clearing.
- A running managed Agentic driver is stopped from automatically issuing another request; staged workspace changes are preserved.
- A canceled request cannot start an AI repair/retry, and late responses are rejected. At response finalization AgentGO atomically closes the request's cancellation window before applying any file operations.
- Cancellation actions are logged in Diagnostics. The API response intentionally reports **cancellation requested / provider not confirmed**; closing the connection cannot guarantee the upstream provider stopped generation or billing.

## Changed/new production files

- `agentgo/main.go` — request registration, output guard, state handling, route and cancellation-safe finalization.
- `agentgo/work_mode_cancel.go` — provider-adapter transport capability, request-ID-scoped cancel endpoint, incomplete-output detection and diagnostic status.
- `agentgo/templates/index.html` — top-header button, confirmation interaction and server-driven visibility.
- `agentgo/version.json` — revision r532.
- `agentgo/PATCH_r532.md` — this note.

## Verification / limits

- Targeted Go unit tests passed: automatic-repair bypass, preserved original response data, unknown adapters hidden, request ID race protection, scoped cancellation without affecting another project. Go package compiled with a **temporary local SQLite placeholder and temporary Go 1.23 module declaration** because the real Go 1.24 toolchain and production SQLite dependency were unavailable in this environment. The shipped source and go.mod were not changed for this workaround.
- Extracted main frontend JavaScript passed Node.js syntax checks after substituting Go template placeholders. Interaction tests passed for header visibility, capability gating, confirmation, request ID submission and hiding when no request is active.
- ZIP contents and archive integrity verified.
- **Not verified here:** production Go 1.24 + SQLite build, Windows UI integration, real provider-side cancellation or billing behavior, and live managed Agentic Mode. Those require user acceptance testing.

## Installation

Apply the contents of `agentgo/` over the existing **r531** source tree. Rebuild AgentGO's Go server (new Go code is included), restart, then hard-refresh the browser (Ctrl+F5). Do not replace your personal configuration or project files.

## Recommended acceptance checks

1. Start a deliberately slow, harmless Work Mode request using a known HTTP adapter. Confirm **Cancel Request** appears after the project name. Click it, then choose **Keep Waiting**; the request should continue.
2. Start another slow request, choose **Cancel Request** in the modal, and verify the prompt is interrupted, the conversation/settings remain intact, and Diagnostics records a best-effort cancellation. The button should disappear.
3. Use a model with an unsupported adapter and verify the button stays hidden.
4. Verify an explicitly incomplete `max_output_tokens` response surfaces a diagnostic failure without performing AI JSON repair or an automatic retry.
