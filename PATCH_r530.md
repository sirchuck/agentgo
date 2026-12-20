# AgentGO r530 — AM-011: JSON Explorer

**Prerequisite:** A current **r529** installation. This is a changed/new-files-only patch, not a full AgentGO distribution.

## Installation

1. Stop AgentGO and back up the existing r529 files.
2. Copy the contents of this patch's `agentgo/` directory into the matching AgentGO directory, preserving its subdirectories and replacing matching files.
3. Restart AgentGO and hard-refresh the browser (Ctrl+F5 on Windows).

This patch changes browser assets, the page template, and the revision file. It contains no Go code or executable changes, so it does not require a new Go executable. It contains no configurations, saved sessions, personal memory, projects, model downloads, or other runtime data.

## Included behavior

Complete, valid JSON in an AI Work Mode reply opens the new JSON Explorer. This includes objects, arrays, strings, numbers, booleans, and null. Ordinary prose, incomplete JSON, Markdown-fenced JSON, and mixed-format replies keep the existing renderer. This is presentation based on the reply's actual syntax; it adds no inference-intent detection, provider JSON toggle, prompt change, or automatic retry.

### Pretty and Raw

- Pretty is the default. Objects and arrays expand and collapse in a scrollable tree, with separate colors for keys and value types.
- Raw shows the original stored, decoded reply text, including its line breaks and numeric spelling.
- The explorer has its own bounded scroll area and does not receive the generic message-collapse control or duplicate code-block toolbars.
- The selected node, expanded branches, view, search, root variable, and scroll positions survive conversation redraws and switching away and back while the same message remains in the current page session. Explorer state is not saved into chat history or persisted across a full browser reload.

### Horizontal breadcrumb navigation

- Click Root or any container breadcrumb to choose a child field or array index.
- Choosing a container offers its next level immediately. Click an earlier breadcrumb to switch branches.
- Field menus support filtering and show 50 entries per page. Deep paths compact the middle ancestors into a searchable menu.
- Clicking a tree row or choosing a search result selects that path. Hovering over a different row shows a separate path preview without changing the selected path used by the copy buttons.

### Copy actions

- **Copy JSON:** the complete original stored reply; no parse/stringify reconstruction.
- **Copy Path:** the selected JavaScript member expression, such as `data.players[0].inventory.gold`.
- **Copy Value:** the exact selected JSON value from the original text. A string includes its JSON quotes and escaping; an object or array includes its original internal formatting.
- **Root variable:** defaults to `data`; change it to a plain JavaScript variable name such as `myvar`. Invalid names disable Copy Path with an inline explanation.

Array indices use `[0]` syntax. Object keys with punctuation, spaces, empty strings, or numeric names use quoted brackets, for example `myvar["third.party"]["0"]["display name"]`. JSON strings and HTML-like values are displayed as literal text. Large numbers, exponent notation, and negative zero retain their source spelling. Duplicate object keys remain visible with a note explaining that ordinary JavaScript paths cannot distinguish their repeated occurrences; Copy Value still copies the selected occurrence exactly.

"Original" means the JSON text already stored in AgentGO's decoded reply. The existing r529 ingestion behavior, including any outer-whitespace trimming before storage, is unchanged.

### Search and large replies

- Case-insensitive literal search covers keys, decoded scalar values, and JavaScript paths. Enter/Shift+Enter and the arrow buttons move among results.
- Navigating to a result opens its ancestors, scrolls within the viewer, updates the selected path and breadcrumbs, and highlights matching rows. A result selected from Raw opens Pretty.
- The tree renders a small visible window of rows rather than thousands of DOM elements. Search yields between batches; very large replies use a background parser when the browser permits it, with a local parser fallback.
- Searches count all matches and expose the first 2,000 for navigation. A message explains when to narrow the search. This limit does not truncate the JSON, copied values, tree navigation, or raw view.
- Full-text transcript export remains noninteractive and includes the complete raw JSON.

XML and other formats are reserved for the next phase.

## Quick acceptance test

Ask the model:

> Return JSON only, with this exact structure: {"players":[{"name":"Frosty","inventory":{"gold":125,"items":["key","map"]}}],"third.party":{"display name":"Path test"}}

1. Use Root → players → [0] → inventory → gold. Copy Path should produce `data.players[0].inventory.gold` and Copy Value should produce `125`.
2. Change the root variable to `myvar`; Copy Path should now start with `myvar`.
3. Search for `display name`. Its path should be `myvar["third.party"]["display name"]`.
4. Copy JSON and compare it with Raw. Both retain the complete stored reply.
5. Switch Pretty/Raw, then cause a normal conversation redraw. Selection and each view's scroll position should remain intact.

## Verification

- All 11 core parser/path/search test groups passed, including strict malformed-JSON cases, exact source spans, integers beyond JavaScript's safe range, Unicode and escaped keys, duplicate keys, 16,000-level nesting, incremental search, and 500 generated comparisons with native JSON parsing.
- Targeted template integration checks passed for valid/invalid JSON, all scalar root types, raw escaping and preservation, AI-only interactive rendering, transcript fallback, collapse exclusions, bounded validation-cache behavior, and revision r530.
- All 16 independent DOM interaction scenarios passed, including breadcrumbs, clipboard success/failure and fallback, custom roots, hover/selection separation, search, keyboard navigation, literal HTML-like text, large trees, menu paging, state restoration, stale-search cancellation, and denied background-worker fallback.
- The 5,000-field DOM fixture stayed at 30 or fewer rendered tree rows. Stylesheet parsing and computed checks passed for the fixed 28px row pitch, hidden panels, positioning, and scroll bounds.
- New JavaScript modules and all three page-inline JavaScript blocks passed syntax checks. ZIP integrity, patch membership, r529 baseline overlay, and unchanged backend files were verified.

**Validation limits:** DOM and computed-style checks used jsdom. A real Chromium executable was unavailable, its normal download was blocked, and the cloud browser could not reach the isolated local fixture. Live visual layout in the Windows app, browser-native clipboard permissions, and live provider compliance still need the normal user acceptance check. No live model requests were made and no unrelated backend test suite was rerun for this frontend-only patch.

## Changed/new files

- `assets/work-mode-json-core.mjs` — source-preserving JSON parser, paths, and incremental search.
- `assets/work-mode-json-worker.mjs` — background parser for large replies.
- `assets/work-mode-json.mjs` — explorer UI, navigation, copies, and view state.
- `assets/work-mode-json.css` — scoped dark styling and responsive layout.
- `templates/index.html` — renderer and lifecycle integration.
- `version.json` — r530.
- `PATCH_r530.md` — these notes.
