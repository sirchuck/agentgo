# AgentGO r535 — AM-019 Configuration Template Protection

**Applies over:** r534
**Next work:** r536 expanded Agentic Terminal UI (not included).
**Computer Management:** Phase 5 reserved for discussion only; no CM features included.

## Changes

- Adds clean `config.example.json` and `models.example.json` with no credentials or custom model settings.
- On first startup, creates a missing `config.json` / `models.json` using its matching example. Uses exclusive file creation; existing files are **never overwritten**, even when malformed.
- Missing/invalid examples produce a clear startup error. Existing invalid active files remain untouched and continue to produce validation/startup errors; no automatic repair occurs.
- Updates the multi-platform release builder to distribute **only** `.example.json` files, not active `config.json` or `models.json`.
- Updates the built-in AgentGO updater to accept the two example files while still excluding active configuration files.
- Documents first-run configuration and update procedures in README.
- Bumps revision `r534` → `r535`.

## Install (manual patch over r534)

1. **Back up** your existing `config.json` and `models.json` before any manual update.
2. Copy the included `agentgo/` tree over your **r534 source**, retaining directory layout.
3. Confirm `config.example.json` and `models.example.json` are in the application root.
4. **Do not rename, delete or replace existing `config.json` or `models.json`.** The patch does not include either file. Your current ports, model registrations, and credentials remain intact.
5. Rebuild AgentGO's Go server and restart it. This patch changes Go source; browser cache clearing is not necessary for this phase.

For a fresh installation from an updated *full* release, AgentGO creates the two active files on its first startup. The default example uses local-only HTTP (`127.0.0.1:5226`) and no HTTPS; configure the active files if you need LAN/HTTPS access.

## Verification

- `gofmt` and Bash shell syntax checks passed.
- Isolated Go 1.23 tests for create-only bootstrap, invalid file protection, missing/bad examples, and in-app updater allow/deny logic passed.
- Existing full-release build-script regression test passed using its fake-Go and cached runtime fixture. Verified full-release output contains `*.example.json` and **no** `config.json` or `models.json`.
- ZIP member list and integrity validated. Confirmed no user-specific config or model files are included.
- **Limitations:** Full AgentGO production Go build/integration on the user's Windows machine was not performed here; installed Go toolchain is 1.23, whereas AgentGO's `go.mod` requires 1.24. The complete existing suite is not certified by these focused tests. Initial first-run behavior still needs a live Windows check.
