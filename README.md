# cc-engine

A Go desktop app (MyGo + libghostty) that lets terminal coding agents — Claude Code, Codex, OpenCode, Grok Build, Antigravity (agy) — work together and hand tasks to each other through terminals, hooks, mods and MCP, without using ACP. It adds three things on top:

- a Multi-Agent Adversarial Council Review
- root-cause analysis for bug fixes
- skills the app learns and refines on its own

Status: planning. See [docs/PLAN.md](docs/PLAN.md).

License: All Rights Reserved (see LICENSE).

## Build

Requires Go 1.27 and [Task](https://taskfile.dev).

```
task build      # bin/cc-engine.exe (icon, manifest, version info embedded)
task run        # build and start
task check      # gofmt + vet + tests
task sign       # Azure Artifact Signing; configure .env from .env.example, then az login
task release    # check + build + sign
```
