# Implementation brief (for parallel implementation agents)

Read docs/PLAN.md (Traditional Chinese) for the product; this file is the
engineering contract. Code, comments and identifiers in English; UI strings in
Traditional Chinese (Taiwan).

## Hard rules
1. **Go only** (module github.com/patyhank/cc-engine, go 1.27). No cgo. Windows 11 is the
   primary platform; keep code portable where cheap (build tags for named pipe vs unix socket).
2. **Stay in your packages.** Each package doc comment names its OWNER. Edit only packages
   you own. The shared contract is read-only for you:
   pkg/model, pkg/extapi, internal/core, internal/paths, internal/bus, internal/projects, main.go.
   If the contract blocks you, do the closest thing that compiles and list the change you need
   under "Contract change requests" in your final report. Adding a dependency to go.mod is OK.
3. **Zero footprint.** Never write to an agent's config dirs (~/.claude, ~/.codex, ~/.grok,
   ~/.gemini, ~/.config/opencode, %APPDATA% equivalents). Everything cc-engine needs is injected
   per launched session (flags / env / temp files under paths.RunDir). Never read credential
   files; login state comes only from the CLI's own status commands.
4. **Tests.** Unit tests for your logic; use t.TempDir() and set CCE_HOME to a temp dir.
   Tests that call real agent CLIs or the network must be skipped unless CCE_LIVE=1.
   You may run `<agent> --help` / `--version` locally to verify flags (claude, codex, opencode,
   grok, agy are installed). Do not start logins or spend quota.
5. **Done means:** `gofmt -l .` empty, `go build ./...`, `go vet ./...`, `go test ./...` all pass.
   Commit on your branch (message ends with
   `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`). Do not push, do not merge.
6. Final report: what works, what is stubbed, how you verified, contract change requests,
   anything other owners must know (exact function names they should call).

## Concepts (see pkg/model)
- **Project** = named group of folders (often several git repos). Tabs, tasks, worktrees,
  artifacts belong to a project. Agents launch in one folder and get the others via
  --add-dir equivalents (LaunchRequest.ExtraDirs).
- **Task** is agent-agnostic; the agent can be swapped. Worktrees/branches/tabs are named after
  the task (e.g. fix/concurrent-logout), never after the agent.
- **Input is the agent's native TUI in a PTY** (plugins/terminal + libghostty). cc-engine never
  builds its own prompt box; it injects via bracketed paste, intercepts image paste, reads OSC
  and hooks.
- **Delegation**: agent calls MCP `delegate` with a HandoffPacket -> a proposed task shows a
  handoff card with countdown (paused as soon as the user edits) -> confirmed -> runs
  interactive (new tab) or headless. Supplements queue until the target is idle
  (or interrupt now). Headless follow-ups use each CLI's resume.

## Process layout
Single exe. No args -> GUI (single instance). Hidden relays used by agents:
`cc-engine mcp --session <id>` (stdio MCP) and `cc-engine hook <agent> <event>` (stdin JSON).
Relays talk to the GUI over internal/ipc. The GUI owns all state and PTYs.

## IPC contract (internal/ipc, owner: bridge)
JSON-RPC 2.0 over a Windows named pipe `\\.\pipe\cc-engine-<user>` (unix socket
`paths.Home()/ipc.sock` elsewhere), newline-delimited. First message must be
`{"method":"auth","params":{"token":...}}`, token read from `paths.Home()/ipc.token` (created by
the GUI, 0600). Methods the GUI serves:
- `hook` params: {agent, event, session, payload(raw)} -> result: optional hook response JSON
  (e.g. a block decision) to print on stdout.
- `mcp.tools` params: {session} -> [{name, description, inputSchema}]
- `mcp.call` params: {session, name, arguments} -> {content:[{type:"text",text}], isError}
The ipc package exports `Serve(ctx, Handler)` for the GUI and `Dial(ctx)` for relays; Handler is
an interface with those three methods, implemented in app by forwarding to tasks/artifacts/exthost.

## Frontend contract (app/web, owner: web; Go bindings in app, owner: app)
Pages are plain HTML/JS embedded with mygo.SetFrontend and shown in MyGo WebViews.
- JS -> Go: `await window.mygo.call("cce.Call", method, args)` (MyGo Bind cannot spell dotted names, so the
  one bound method "cce.Call" dispatches on the contract method name below; app/web/common.js wraps it as
  `cce.call(method, args)`). Extension pages use the same bridge: `ext.call {ext, view, method, args}` is routed by
  exthost to the extension's optional `extapi.ViewHandler.HandleView`; `ext.views`, `ext.kinds`, `ui.openArtifact{id}`
  also exist. Extension pages are served under `/ext/<ext id>/panel/<view id>/<file>` and
  `/ext/<ext id>/kind/<artifact kind>/<file>`; inside iframes (which get no bridge) they borrow `window.parent.mygo`.
  Methods: projects.list, sessions.list, output.list{session,limit}, tasks.list{project},
  tasks.get{id}, tasks.confirm{id,edit?}, tasks.hold{id}, tasks.cancel{id},
  tasks.supplement{id,text,images,interrupt}, artifacts.list{project,session},
  artifacts.get{id}, artifacts.comment{id,version,anchor,text,images},
  artifacts.send{id,target:{agent,model,session?}}, agents.list, attachments.save{dataURL}
  -> {path}, ui.focusSession{id}.
- Go -> JS: `cce.event` carrying model.Event (JSON); `cce.ext` carrying {ext, view, msg} for
  `UI().Post` (a map msg with `"open": true` also reveals the panel). Pages subscribe with
  `window.mygo.on(name, fn)`.
- Views: `output.html?session=<id>` (top pane), `panel.html?view=artifacts|tasks|ext:<id>&project=<id>`
  (right panel), `ext.html?id=<extension view id>` (full tabs). Each page must also run in a
  plain browser with a mock bridge (`app/web/mock.js`, enabled when window.mygo is missing).
- Style: Windows Terminal "efficiency": Segoe UI Variable + Cascadia Mono, 4px radius, dense,
  colors term #0C0C0C chrome #1C1C1C pane #141414 surface #202020 flyout #2B2B2B line #2E2E2E
  line2 #3D3D3D text #F3F3F3 muted #ADADAD dim #8E8E8E accent #60CDFF warn #F2C661 ok #6CCB5F
  err #FF99A4. Design reference: https://claude.ai/artifact/JCBYti4MVQaQmNNtKCwgn7 (may be
  unreachable for you; the description in PLAN.md §1.8 / §3 is sufficient).

## Ownership
| Owner | Packages |
|---|---|
| agents | internal/agents |
| worktree | internal/worktree |
| bridge | internal/ipc, internal/mcp, internal/hooks, internal/relay |
| tasks | internal/tasks |
| artifacts | internal/artifacts, internal/exthost, ext/design |
| app | app (except app/web) |
| web | app/web, internal/transcript |
| council | ext/council |
| rootcause-skills | ext/rootcause, ext/skills |

Depend on other owners only through internal/core interfaces (constructor injection) so you can
test with fakes and compile before they finish.

## ACP agents (agy, opencode, grok)

These three run entirely over the Agent Client Protocol (`internal/acp`); only Claude Code and Codex
remain native PTY TUIs (`model.AgentID.UsesACP()`). cc-engine renders the ACP conversation itself
(`app/web/acp.html?session=<id>`) with its own terminal-styled input box.

- Launch: `core.LaunchRequest.Protocol = "acp"` makes `agents.Launch` return a plan with
  `Protocol "acp"` and `plan.ACP` (first prompt, images, resume id, model, MCP relay). The MCP relay
  travels in `session/new`, so no agy/opencode/grok config file or GROK_HOME overlay is written.
  `grok --plugin-dir` exists only on `grok agent`, not on the main `grok` CLI.
- Host: `acp.Session` (Start / Prompt / Cancel / Respond / Close / State). Prompts while a turn runs
  queue; `interrupt` cancels then sends. Output items use stable IDs (chunks update in place).
- Headless tasks: `acp.Runner` implements `tasks.Runner` (permissions auto-approved).
- App integration points are listed at the top of `app/acp.go`.
- Bridge methods: acp.prompt, acp.cancel, acp.permission, acp.state, acp.complete, acp.mode,
  acp.model, acp.config. Events: `acp` (UIs refetch acp.state) and `usage`.
