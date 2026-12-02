package tasks

import (
	"fmt"
	"strings"

	"github.com/patyhank/cc-engine/pkg/model"
)

// RenderHandoff renders the markdown prompt the receiving agent starts with.
func RenderHandoff(t model.Task) string {
	var b strings.Builder
	h := t.Handoff
	fmt.Fprintf(&b, "# Task: %s\n\n", t.Title)
	b.WriteString("You were delegated this task by another agent session. Everything you need is below.\n\n")
	b.WriteString("## Goal\n\n" + strings.TrimSpace(t.Goal) + "\n\n")
	if s := strings.TrimSpace(t.DoneWhen); s != "" {
		b.WriteString("## Done when\n\n" + s + "\n\n")
	}
	if s := strings.TrimSpace(h.Summary); s != "" {
		b.WriteString("## Context summary\n\n" + s + "\n\n")
	}
	if len(h.Files) > 0 {
		b.WriteString("## Relevant files\n\n")
		for _, f := range h.Files {
			switch {
			case f.StartLine > 0 && f.EndLine > f.StartLine:
				fmt.Fprintf(&b, "- %s:%d-%d\n", f.Path, f.StartLine, f.EndLine)
			case f.StartLine > 0:
				fmt.Fprintf(&b, "- %s:%d\n", f.Path, f.StartLine)
			default:
				fmt.Fprintf(&b, "- %s\n", f.Path)
			}
		}
		b.WriteString("\n")
	}
	if len(h.Logs) > 0 {
		b.WriteString("## Logs\n\n")
		for _, l := range h.Logs {
			b.WriteString("```\n" + strings.TrimRight(l, "\n") + "\n```\n\n")
		}
	}
	if len(h.Artifacts) > 0 {
		b.WriteString("## Artifacts\n\n")
		for _, a := range h.Artifacts {
			fmt.Fprintf(&b, "- %s\n", a)
		}
		b.WriteString("\n")
	}
	if len(h.Images) > 0 {
		b.WriteString("## Images\n\n")
		for _, im := range h.Images {
			fmt.Fprintf(&b, "- %s\n", im)
		}
		b.WriteString("\n")
	}
	if s := strings.TrimSpace(h.Notes); s != "" {
		b.WriteString("## Notes from the user\n\n" + s + "\n\n")
	}
	if len(t.Supplements) > 0 {
		b.WriteString("## Additional instructions\n\n")
		for _, s := range t.Supplements {
			b.WriteString("- " + strings.ReplaceAll(supplementText(s), "\n", "\n  ") + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("## Reporting back\n\n")
	if t.Mode == model.ModeHeadless {
		b.WriteString("You are running headless. Finish with a final message that states what you did, the outcome against the done-when criteria, and anything the delegator must know. That message is returned as the task result.\n")
	} else {
		fmt.Fprintf(&b, "When finished, call the MCP tool `task_report` with task id `%s` and a summary of what you did and the outcome against the done-when criteria. If you cannot continue, report that too, and say what you need.\n", t.ID)
	}
	return b.String()
}
