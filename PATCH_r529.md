# AgentGO r529 — AM-010: User-requested JSON inside the AgentGO envelope

**Prerequisite:** Apply this changed-files-only patch to a current **r528** source installation. The ZIP is not a full AgentGO distribution.

## Installation

1. Stop AgentGO and back up your current r528 installation/source.
2. Copy the contents of the patch's `agentgo/` directory over the matching AgentGO source directory, preserving subdirectories.
3. Rebuild and restart AgentGO using your normal Windows build process; reload Work Mode in the browser.

This patch does not include or overwrite configurations, personal memory, projects, saved chat sessions, model downloads, or other runtime data.

## AM-010 — Locked compact JSON instructions

The following text is included *verbatim* in the Work Mode Builder's instructions (native-schema and prompt-enforced JSON), Observer Review Worker's instructions, and the Agentic Builder's instructions:

> **USER-REQUESTED JSON OUTPUT**
>
> Always preserve AgentGO's required JSON envelope and fields.
>
> If the user requests JSON, place their complete JSON inside AgentGO's "reply" field as a valid, escaped JSON string, following the user's requested structure or schema exactly.
>
> For JSON-only user requests, include no explanations, Markdown, HTML, or additional text inside "reply".
>
> AgentGO will display the decoded "reply" contents unchanged.

The provider continues to receive AgentGO's existing *outer* JSON schema. The model interprets whether the user's request needs JSON; AgentGO does **not** add keywords, a JSON output toggle, a secondary response schema, a second inference call, or an automatic retry.

The optional small-model polish pass is also instructed not to restyle or alter JSON-only replies.

## Literal JSON rendering and copying

When an AI's decoded `reply` is itself a valid standalone JSON object, array, or string value, Work Mode treats it as literal content, not HTML, Markdown, or an HTML preview. The JSON is HTML-escaped safely into a code block; line breaks and JSON characters are preserved. The existing **Copy message** action preserves the stored JSON without normal prose whitespace cleanup. This is syntax-based *presentation* only; it does not determine the user's output intent or change the provider's response contract. Ordinary text and HTML replies keep their prior rendering behavior.

## Verification and limitations

- The locked compact prompt was verified byte-for-byte in the Go source, and the revision was confirmed as `r529`.
- Go source syntax parsed successfully for both changed Go files; `gofmt -d` reported no changes.
- Template inline JavaScript syntax passed Node.js checks after replacing Go-template runtime placeholders with test values.
- Targeted JavaScript behavioral tests passed for literal JSON rendering/copying of object, array, and string replies, HTML-like/Markdown-like JSON values, blank-line preservation, and ordinary HTML/prose handling.
- ZIP CRC/integrity and a changed-files-only manifest were verified.
- **Full Go compilation and full production tests were not possible here**: local Go is `1.23.2`, the project requires Go `1.24.0`, and external toolchain downloads are unavailable. The earlier r528 release likewise did not include a fresh Go build.
- Live provider/model compliance, your long Castle Frost schema, and the running Windows build still require acceptance testing. This patch changes how JSON is requested and displayed; it does not guarantee that every model will always generate correct user-schema JSON. It adds no automatic retries.

## Changed/new files

- `main.go` — compact prompt and small-model JSON-only guard.
- `agentic_protocol.go` — same prompt for Agentic Builder.
- `templates/index.html` — literal JSON display and exact copy handling.
- `version.json` — r529.
- `PATCH_r529.md` — these notes.
