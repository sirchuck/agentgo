# AgentGO r528 — AM-009 Work Mode status popup polish

## Prerequisite

Install this **changed-files-only** patch on top of **r527**. It is not a replacement for the earlier patch.

1. Stop AgentGO and back up your current installation/source.
2. Overlay the ZIP's `agentgo/` files onto the corresponding AgentGO source folder, preserving paths.
3. Rebuild and restart AgentGO using your normal workflow; reload Work Mode in the browser.

No configuration, credentials, memory, project files, or runtime data are included.

## AM-009 — Locked adjustments

1. Hover activation is limited to the opening statistics element `.work-mode-input-summary.work-mode-status-item`; other status-line text and buttons do not open the window.
2. The popup now sits **30px farther above** the status bar (38px separation instead of 8px). The bar remains visible below the window.
3. The close button's X is replaced by a centered SVG icon; its hit area and click-to-close action are preserved.

The popup stays open while the user moves from the summary to the window. The short closing grace period was adjusted for the larger gap. Moving away to other footer items closes an unpinned popup, but a **pinned** popup remains until its X is clicked. Clicking other footer controls retains their existing behavior.

## Verification

- JavaScript syntax check passed for `assets/work-mode-status.mjs`.
- Headless Chromium interaction tests passed at 1100×900 and 680×500: summary-only hover; popup position; X centering; hover exit and popup-to-footer exit; pinning; footer click; close by X.
- ZIP integrity and file contents verified.
- A new Go build could not run here: the environment has Go 1.23, while the project requires Go 1.24, and network access to download the toolchain is blocked. This patch changes no Go source; prior r527 build verification remains the latest Go compilation check.
- Live behavior in your Windows/Chrome instance still needs acceptance testing.
