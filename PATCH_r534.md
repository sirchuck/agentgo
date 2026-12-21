# AgentGO r534 — AM-018 Standalone Structured Data Explorer

**Applies over:** r533  
**Revision:** r534  
**Scope:** Frontend and version update only; no Go source changed.

## Changes

- Adds a **J** button immediately left of the 3D Studio button in the Work Mode ProjectWork sidebar.
- Launches a dedicated **read-only Structured Data Explorer** for JSON, YAML (`.yaml`/`.yml`) and XML.
- When exactly **one supported ProjectWork file is selected**, reads it with the existing `/api/file` read-only endpoint and opens the explorer automatically.
- When **zero or multiple supported files** are selected, opens the empty import panel; no file is chosen arbitrarily.
- Allows pasted data, single local file selection and local file drag-and-drop.
- Reuses the existing Pretty/Raw, search, interactive breadcrumbs, path preview, Copy Original/JSON, Copy Path and Copy Value UI.
- Imports do not create a Work Mode chat message or send any data to an AI provider. Nothing is saved or edited.
- Automatic format recognition remains conservative for YAML. Users can explicitly select YAML for simpler valid mappings. Local files with supported extensions are parsed using their extension and validated.
- XML DTD and entity declarations remain blocked; all source text is displayed as inert data.
- Sets a **5 MB** input size limit for the standalone explorer to avoid unexpectedly blocking the browser on large documents. The source is never modified.

## Installation

1. Apply the contents of the `agentgo/` folder over **r533**, preserving directory structure. Keep existing user configuration and ProjectWork files.
2. Restart AgentGO or refresh its static asset service, then use **Ctrl+F5** to refresh the browser.
3. A new Go executable build is not required by this patch (no Go files changed).

## Focused acceptance checks

1. With one `.json` file selected in ProjectWork, click **J**. Verify the file opens automatically and Copy Original is unchanged.
2. With two `.json` files selected, click **J**. Verify the empty import panel opens and no file is read automatically.
3. Paste a simple YAML mapping, optionally choosing YAML manually for ambiguous source. Verify Pretty, Raw, breadcrumbs and Copy Path.
4. Drop a local `.xml` file into the import panel. Verify the read-only explorer opens without adding a chat message.
5. Close the popup. Verify the prior Work Mode conversation and files remain untouched.

## Verification and limitations

- JavaScript modules passed Node syntax checks.
- An isolated Chromium harness passed **22** checks covering import, formatting, search/navigation, copying exact text, single/multiple selection, upload, XML DTD rejection, mobile layout and absence of script errors.
- The two desktop/mobile layouts were visually inspected.
- The isolated browser run used a simulated ProjectWork read bridge; the integrated Windows/AgentGO server must still be acceptance-tested.
- The existing JSON/YAML/XML viewer's complex edge cases and real Windows file drag-and-drop were not exhaustively retested.
