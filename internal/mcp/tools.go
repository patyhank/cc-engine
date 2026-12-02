package mcp

import (
	"encoding/json"

	"github.com/patyhank/cc-engine/pkg/model"
)

type obj = map[string]any

func str(desc string) obj { return obj{"type": "string", "description": desc} }
func num(desc string) obj { return obj{"type": "integer", "description": desc} }
func boolean(desc string) obj {
	return obj{"type": "boolean", "description": desc}
}
func strs(desc string) obj {
	return obj{"type": "array", "items": obj{"type": "string"}, "description": desc}
}

func schema(required []string, props obj) json.RawMessage {
	s := obj{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	b, _ := json.Marshal(s)
	return b
}

func tool(name, desc string, required []string, props obj) Tool {
	return Tool{Name: name, Description: desc, InputSchema: schema(required, props)}
}

// CoreTools returns the cc-engine core tools. Descriptions are prompt text:
// they teach the agent when to delegate and how to use the rest.
func CoreTools() []Tool {
	agents := make([]string, len(model.AllAgents))
	for i, a := range model.AllAgents {
		agents[i] = string(a)
	}
	return []Tool{
		tool("delegate",
			"Propose handing a self-contained piece of work to another agent session that runs in parallel, in its own task-named git worktree. "+
				"The user sees a handoff card with a short countdown and can edit or cancel it before anything starts; you get back a task id immediately and do not block. "+
				"DELEGATE WHEN: the work is independent of what you are doing now (a separate bug, a refactor in another folder or repo of the project, writing tests, "+
				"a migration, a research or review pass); it would take long or flood your context with output; it benefits from a different agent or model "+
				"(for example a stronger reviewer or a cheaper bulk editor); or the user asked you to split work or to hand it off. "+
				"DO NOT DELEGATE when the step is small, when you need its result for your very next edit and cannot continue without it, or when it needs the conversation history only you have and you cannot summarize it. "+
				"Write 'goal' so a fresh agent with no memory of this chat can start: state the outcome, constraints and what is out of scope. "+
				"Put the facts it needs in 'handoff' (summary of what you learned, relevant files with line ranges, failing logs, artifact ids, image paths) instead of making it rediscover them. "+
				"Set 'doneWhen' to a checkable condition such as a command that must pass. "+
				"A project may have several folders (repos): set 'folder' to the one the work belongs to. "+
				"After delegating, keep working on your own part, then use task_wait or task_get to collect the result; use task_supplement to add instructions later.",
			[]string{"title", "goal"},
			obj{
				"title":      str("Short task-first title (3-8 words), also used to name the branch, e.g. 'Fix concurrent logout'."),
				"goal":       str("What the delegated agent must achieve. Self-contained; assume it has not seen this conversation."),
				"doneWhen":   str("Objective completion criterion, e.g. 'go test ./auth/... passes and the race detector is clean'."),
				"agent":      obj{"type": "string", "enum": agents, "description": "Which agent should do it. Omit to let the user's default apply."},
				"model":      str("Model for that agent (e.g. 'opus', 'gpt-5'). Omit for the agent's default."),
				"mode":       obj{"type": "string", "enum": []string{string(model.ModeInteractive), string(model.ModeHeadless)}, "description": "interactive opens a new tab with the agent's TUI the user can watch and steer (default for substantial work); headless runs in the background and only reports a result (good for small mechanical jobs)."},
				"isolate":    boolean("Run in a new git worktree on its own branch so edits cannot collide with yours. Default true for code changes; set false only for read-only work."),
				"branchHint": str("Optional branch name hint, e.g. 'fix/concurrent-logout'. Named after the task, never after the agent."),
				"project":    str("Project id, if different from the current session's project."),
				"folder":     str("Absolute path of the project folder (repo) the task works in. Defaults to the current session's folder."),
				"handoff": obj{
					"type":        "object",
					"description": "Context packet for the receiving agent.",
					"properties": obj{
						"summary": str("What has been done and decided so far, what you know, and what you tried that failed."),
						"files": obj{
							"type":        "array",
							"description": "Files (and optional line ranges) to read first.",
							"items": obj{
								"type": "object",
								"properties": obj{
									"path":      str("File path, absolute or relative to the folder."),
									"startLine": num("First relevant line (1-based)."),
									"endLine":   num("Last relevant line."),
								},
								"required": []string{"path"},
							},
						},
						"logs":      strs("Relevant log or error excerpts, verbatim."),
						"artifacts": strs("Artifact ids (from artifact_create) the agent should read."),
						"images":    strs("Absolute paths of images to attach (screenshots, mockups)."),
					},
					"required": []string{"summary"},
				},
				"autoSendSeconds": num("Countdown before the handoff card is sent automatically. The countdown pauses as soon as the user edits the card. 0 means wait for explicit confirmation."),
			}),
		tool("task_report",
			"Report the outcome of the task you were delegated (its id is in your handoff prompt and in CCE_TASK_ID). Call it once when you are finished, or when you are blocked and need the user. "+
				"The summary is returned to whoever delegated the task. Without this call the delegator only learns that your session ended.",
			[]string{"id", "summary"},
			obj{
				"id":      str("Task id from your handoff."),
				"summary": str("What you did, the outcome against the done-when criteria, and anything the delegator must know."),
				"status":  obj{"type": "string", "enum": []string{"done", "failed", "blocked"}, "description": "done (default), failed, or blocked when you cannot continue without the user."},
			}),
		tool("task_wait",
			"Block until a delegated task finishes, becomes blocked on the user, or the timeout elapses; returns its state and result so far. "+
				"Call it only when you have nothing else useful to do; prefer short timeouts and keep working in between.",
			[]string{"id"},
			obj{
				"id":             str("Task id returned by delegate."),
				"timeoutSeconds": num("Maximum seconds to wait (default 60, max 600)."),
			}),
		tool("task_get",
			"Get a delegated task's current state (proposed, queued, running, blocked, done, failed, cancelled), result, worktree/branch and supplements. Non-blocking.",
			[]string{"id"},
			obj{"id": str("Task id.")}),
		tool("task_supplement",
			"Send extra instructions to a task that is already running (a correction, new constraint or answer to its question). "+
				"By default the text is queued and delivered when the task's agent is idle; set interrupt only when it must change course right now.",
			[]string{"id", "text"},
			obj{
				"id":        str("Task id."),
				"text":      str("The instruction to add."),
				"images":    strs("Absolute image paths to attach."),
				"interrupt": boolean("Deliver immediately instead of waiting for the agent to be idle."),
			}),
		tool("artifact_create",
			"Publish a deliverable the user should review in the side panel instead of pasting it into chat: a design doc, plan, report, diagram, mockup or HTML page. "+
				"The user can comment on it and send feedback back to you. Prefer an artifact over a long chat message whenever the output is longer than a screen, is meant to be revised, or is visual. "+
				"Kinds: markdown, html, mermaid, plan, image. For single-file kinds use the key 'index' in files.",
			[]string{"kind", "title", "files"},
			obj{
				"kind":  str("Artifact kind: markdown | html | mermaid | plan | image, or an extension-provided kind."),
				"title": str("Title shown on the tab."),
				"files": obj{
					"type":                 "object",
					"description":          "Map of relative path to file content. Single-file kinds use the key 'index'. An HTML artifact may include extra files (css, js) next to index.",
					"additionalProperties": obj{"type": "string"},
				},
			}),
		tool("artifact_update",
			"Publish a new version of an existing artifact (for example after addressing the user's comments). Only the files you pass are replaced; others carry over.",
			[]string{"id", "files"},
			obj{
				"id":   str("Artifact id."),
				"note": str("One line describing what changed in this version."),
				"files": obj{
					"type":                 "object",
					"description":          "Map of relative path to new content.",
					"additionalProperties": obj{"type": "string"},
				},
			}),
		tool("artifact_get",
			"Read an artifact: its files plus the user's unsent comments with their anchors. Use it to fetch review feedback or to read an artifact referenced in a handoff.",
			[]string{"id"},
			obj{
				"id":      str("Artifact id."),
				"version": num("Version number; default is the latest."),
			}),
		tool("sessions_list",
			"List the agent sessions (tabs) currently open, with agent, project, folder, branch, task and state (idle, working, blocked, done). Use it to see what else is running before delegating or to find a session to coordinate with.",
			nil,
			obj{"project": str("Only sessions of this project id.")}),
		tool("projects_list",
			"List the projects known to cc-engine. A project is a named group of folders (usually several git repos, e.g. backend + frontend + docs); use it to pick the right 'project' and 'folder' for delegate.",
			nil,
			obj{}),
	}
}
