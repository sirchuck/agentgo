# AgentGO r531 — Structured Data Explorer (AM-012, AM-013, AM-014)

**Baseline:** r530. **New revision:** r531.  This is a changed/new-files-only patch; it does not include personal configuration, runtimes, user work, or database files.

## Included

- **AM-012:** Hide visible scrollbars inside the breadcrumb picker and both Pretty/Raw bodies while retaining mouse-wheel, touchpad, touch, keyboard and pagination behavior. Also keeps the breadcrumb/path strips uncluttered.
- **AM-013:** Show the selected field's short value beside **Selected path**, using light-gray text; strings are truncated near 20 characters, numbers and booleans show their values, objects and arrays show compact size summaries. Hovering a different row temporarily previews its path and value on the existing hover-help line, without changing the locked selected value.
- **AM-014:** Extend the existing JSON Explorer into a shared **JSON / XML / YAML** explorer. XML paths are XPath with 1-based repeated-element positions; namespace-aware elements/attributes use local-name + namespace-uri expressions. YAML paths use JavaScript-style object properties and zero-based array indices. XML and YAML retain Pretty/Raw, search, horizontal interactive breadcrumb pickers, Copy Original, Copy Path and Copy Value.
- **Conservative YAML recognition:** Only clearly structured YAML documents open in the YAML explorer; ambiguous text remains ordinary Work Mode text. A valid explicit `---` document marker can establish confidence. Unsupported YAML constructs remain in ordinary text instead of being silently interpreted. YAML aliases are shown as references without expansion, preventing cycles.
- **Original response integrity:** Copy JSON (JSON) or Copy Original (XML/YAML) uses the unmodified original response. No conversion functionality, manual mode toggles, auto-retries, model prompts, Go handlers or database changes.

## Design limitations / safeguards

- XML with DTD/entity declarations is intentionally excluded from explorer parsing for safety. XML contents are rendered as inert text, not HTML.
- The YAML parser deliberately accepts a conservative subset of YAML structures (common mappings, sequences, flow collections, quoted/plain scalars, block text, anchors, alias references and comments); custom tags, multiple documents and other uncommon/ambiguous syntax stay in the ordinary message renderer. This policy prevents misidentifying normal conversation as YAML.
- A selected XML element's **Copy Value** serializes that element; copying an entire response uses **Copy Original** and preserves its exact bytes/text, including whitespace.
- XML/YAML detection is performed locally in the browser without AI requests or any remote library downloads.

## Changed files

- `agentgo/assets/work-mode-json.mjs` — multi-format explorer UI and path/value preview.
- `agentgo/assets/work-mode-structured-core.mjs` — new safe XML and conservative YAML navigation parsers.
- `agentgo/assets/work-mode-json.css` — hidden scrollbars, value preview and format-specific styling.
- `agentgo/templates/index.html` — auto-detection and viewer bootstrapping.
- `agentgo/version.json` — r531 revision marker.
- `agentgo/PATCH_r531.md` — this note.

## Verification

- Reconstructed source by applying r527, r528, r529 and r530 patches in order to the original r526 baseline.
- Node.js syntax checks passed for modified and imported modules.
- **Chromium-based isolated browser harness:** JSON regression copy, XML XPath selection and copy (including repeated siblings and namespaces), XML search and attribute copy, YAML navigation and copy, selected-value preview, strict YAML ambiguity rejection, XML DTD rejection, hidden scrollbar CSS, breadcrumb paging and copy-original preservation all passed.
- More than 20 focused assertions passed across interaction and advanced tests; no page exceptions were reported.
- ZIP inventory/integrity checked. **Not** a live Windows/real-provider acceptance test; final confirmation should be done in AgentGO Work Mode on the user's installation.
- No Go files were changed; a fresh Go compilation was not necessary for this frontend-only patch.

## Installation

Apply the contents of `agentgo/` over an existing **r530** source tree, preserving directory structure. Restart AgentGO and hard-refresh the browser (**Ctrl+F5**).

## First acceptance checks

1. Ask the Builder for a small XML document containing a `players` element with two repeated `player` elements and attributes. Verify the XML Explorer and an XPath like `/game/players/player[2]/@name`.
2. Ask for YAML with nested objects and two array items, then navigate `Root → players → [1] → inventory → gold` and copy the path.
3. Confirm **Copy Original**, selected-value preview, and scrolling in the breadcrumb menu and Pretty/Raw pane. Verify casual indented prose does not become a YAML Explorer.
