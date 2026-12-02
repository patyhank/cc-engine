# agy (Antigravity CLI) integration notes

Verified locally on 2026-12-02 with `agy --help`, `agy mcp --help`, `agy plugin list` and by listing
file names / JSON key structure under ~/.gemini (no credential or token files were read; values masked).

## MCP
- `agy mcp list` reads **~/.gemini/config/mcp_config.json** (matches the servers listed).
  Shape: `{"mcpServers": {"<name>": {"command": "...", "args": [...]} | {"url": "...", "headers": {...}}}}`.
- `agy mcp add/remove/enable/disable` edit that same file; they are persistent, not per session.
- `--settings` ("this session only, never saved") takes settings.json keys; it rejects MCP/hook keys.
- ~/.gemini/antigravity-cli/settings.json holds model/orchestrator/trustedWorkspaces only, not MCP.
- ~/.gemini/config/config.json holds plugin enablement and userSettings (agy rewrites it itself); not touched.
- mcp_oauth_tokens.json is credential material: never read.

## Hooks
- agy has no hooks key in settings. Hooks exist only via plugins: ~/.gemini/config/plugins/<name>/{plugin.json,hooks.json}
  with `{"<plugin>": {"PreInvocation"|"PreToolUse"|"Stop": [...]}}`, enabled through config.json "plugins".
- Injecting one would mean writing a plugin dir and editing config.json (a file agy mutates constantly).
  Not done: agy sessions use the idle heuristic (process alive + output silence) instead. Possible follow-up.

## Overlay (agyoverlay.go) - the approved zero-footprint exception, agy only
- AcquireAgy(session, relayExe) in Launch (buildAgy, only when a relay exe is set, i.e. interactive/task launches);
  ReleaseAgy(session) in plan.Cleanup; RecoverAgy() at GUI startup (app/app.go).
- Adds one `"cc-engine": {"command": <cc-engine.exe>, "args": ["mcp"]}`. No --session arg: the shared entry relies on the
  relay's CCE_SESSION fallback, so agy must pass its environment to MCP children (unverified, needs a live run).
- Refcount in ~/.cce/run/agy-overlay.json (sessions with owner pid), guarded by ~/.cce/run/agy-overlay.lock.
- Full byte backup: ~/.cce/backup/agy/<timestamp>/mcp_config.json.
- Restore: if the file is byte-identical to what we wrote, restore the backup bytes; otherwise remove only our entry if it
  still equals what we injected. If the file is invalid JSON, or our entry was edited, leave it and return a warning
  (logged; includes the backup path). A pre-existing "cc-engine" entry is never overwritten (injection skipped + warning).
- Crash recovery: journal sessions whose owner pid is dead are dropped; with none left, the config is restored.
