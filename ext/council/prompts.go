package council

import (
	"fmt"
	"strings"
)

// Every user prompt starts with a "[[CCE:<kind>]]" tag line. It documents the
// phase for the model and lets tests route scripted replies.
const (
	tagPlanner = "[[CCE:planner]]"
	tagOpening = "[[CCE:opening]]"
	tagDraft   = "[[CCE:draft]]"
	tagVote    = "[[CCE:vote]]"
	tagFinal   = "[[CCE:final]]"
	tagBreaker = "[[CCE:breaker]]"
	tagRepair  = "[[CCE:repair]]"
)

const jsonOnly = "Reply with ONE JSON object and nothing else (no prose, no markdown fences). Write the text values in the same language as the problem statement."

const antiHallucination = `Anti-hallucination rules:
- Ground every claim in the problem statement, the context or the grounding material below. Quote it in "evidence".
- If you are not sure, or the material does not say, write [UNVERIFIED] in the text and set "verified": false. Unverified major claims are downgraded to minor.
- Never invent data, settings, APIs, numbers or facts. Never modify files or run commands: you are read-only.`

func chairSystem() string {
	return `You are the chair of an adversarial review council. You integrate the seats' statements fairly, de-duplicate and grade issues (major = blocks acceptance, minor = polish), downgrade claims without grounding, and write precise drafts and final reports.
` + antiHallucination
}

func seatSystem(s Seat) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are a seat on an adversarial review council.\nSeat: %s (%s)\nStance: %s\n", s.ID, s.Name, s.Stance)
	if len(s.Focus) > 0 {
		fmt.Fprintf(&b, "Review lenses: %s\n", strings.Join(s.Focus, "; "))
	}
	b.WriteString("BOUNDARY LOCKS (hard limits; never violate or step around them):\n")
	for _, x := range s.Boundaries {
		b.WriteString("- " + x + "\n")
	}
	b.WriteString(antiHallucination)
	return b.String()
}

func problemBlock(st *State, grounding string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Problem\n%s\n", st.Problem)
	if st.Context != "" {
		fmt.Fprintf(&b, "\n## Context\n%s\n", st.Context)
	}
	if len(st.Folders) > 0 {
		fmt.Fprintf(&b, "\n## Project folders\n%s\n", strings.Join(st.Folders, "\n"))
	}
	if grounding != "" {
		fmt.Fprintf(&b, "\n## Grounding material (cite only this)\n%s\n", grounding)
	}
	return b.String()
}

func formatIssues(issues []Issue, includeResolved bool) string {
	var b strings.Builder
	for _, i := range issues {
		if i.MergedInto != "" || (!includeResolved && i.Status == IssueResolved) {
			continue
		}
		flag := ""
		if i.Unverified {
			flag = " [UNVERIFIED]"
		}
		fmt.Fprintf(&b, "%s [%s/%s] by %s", i.ID, i.Severity, i.Status, i.Seat)
		if i.Area != "" {
			fmt.Fprintf(&b, " (%s)", i.Area)
		}
		fmt.Fprintf(&b, ": %s%s\n", i.Text, flag)
	}
	if b.Len() == 0 {
		return "(none)\n"
	}
	return b.String()
}

func plannerPrompt(st *State, grounding string, allowed []string, maxSeats int, lateTags []string, maxRounds int) string {
	return fmt.Sprintf(`%s
Assemble a review council for the problem below. Pick 3 to %d seats with distinct stances (include at least one hard critic and one user/consumer voice when relevant). Give each seat boundary locks (limits it must respect, e.g. "treat existing data as ground truth; do not invent settings"), an entry_round, a one-line reason, and a model from this list: %s.
Mix models from different agents for diverse viewpoints. Subjective roles (tags such as %s) normally enter from round 2; set entry_locked=true only to override that deliberately.
Also give an agenda: one focus per round for %d rounds (e.g. core rules -> systems and edge cases -> experience and polish).
%s
Schema: %s

%s`, tagPlanner, maxSeats, strings.Join(allowed, ", "), strings.Join(lateTags, "/"), maxRounds, jsonOnly, schemaPlanner, problemBlock(st, grounding))
}

func openingPrompt(st *State, grounding string, r *Round, seat Seat, prev string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nSeat: %s\nRound %d of %d. Focus of this round: %s\n", tagOpening, seat.ID, r.N, st.MaxRounds, r.Focus)
	b.WriteString("Give your opening statement: your proposal and the defects you see. Mark each defect major (blocks acceptance) or minor. If a defect challenges another seat's position, put that seat id in \"against\".\n")
	if seat.EntryRound == r.N && r.N > 1 {
		b.WriteString("You are joining late: read the previous draft and open issues first, then add what the earlier seats missed.\n")
	}
	if seat.Origin == OriginBreaker {
		b.WriteString("You were added because the council is deadlocked. Bring an outside perspective that unsticks it.\n")
	}
	b.WriteString(jsonOnly + "\nSchema: " + schemaOpening + "\n\n")
	b.WriteString(problemBlock(st, grounding))
	if prev != "" {
		fmt.Fprintf(&b, "\n## Previous final\n%s\n", prev)
	}
	fmt.Fprintf(&b, "\n## Open issues so far\n%s", formatIssues(st.Issues, false))
	return b.String()
}

func draftPrompt(st *State, grounding string, r *Round, prev string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nRound %d. Integrate the opening statements into draft v%d. De-duplicate issues (merges), re-grade severity, downgrade claims without grounding, and keep issue ids stable. Issues marked [UNVERIFIED] without evidence must not stay major.\n", tagDraft, r.N, r.N)
	b.WriteString(jsonOnly + "\nSchema: " + schemaDraft + "\n\n")
	b.WriteString(problemBlock(st, grounding))
	fmt.Fprintf(&b, "\nRound focus: %s\n", r.Focus)
	if prev != "" {
		fmt.Fprintf(&b, "\n## Previous final\n%s\n", prev)
	}
	b.WriteString("\n## Opening statements\n")
	for _, s := range r.Openings {
		if s.Error != "" {
			continue
		}
		fmt.Fprintf(&b, "### %s\n%s\n", s.Seat, s.Proposal)
	}
	fmt.Fprintf(&b, "\n## Issues (all, with ids)\n%s", formatIssues(st.Issues, true))
	return b.String()
}

func votePrompt(st *State, grounding string, r *Round, seat Seat) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nSeat: %s\nRound %d. Vote on the chair's draft v%d: approve, approve_with_amendments or reject. List which issue ids STILL HOLD (standing_issues) and which you consider resolved by the draft (resolved_issues). Add amendments and any new issues. Issues you do not list as standing are treated as resolved.\n", tagVote, seat.ID, r.N, r.N)
	b.WriteString(jsonOnly + "\nSchema: " + schemaVote + "\n\n")
	b.WriteString(problemBlock(st, grounding))
	fmt.Fprintf(&b, "\n## Draft v%d\n%s\n\n## Issues\n%s", r.N, r.Draft, formatIssues(st.Issues, false))
	return b.String()
}

func finalPrompt(st *State, grounding string, r *Round) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nRound %d. Write this round's final text, taking the votes and amendments into account. Update issue status: resolved only when a vote or amendment actually settled it. Do not mark an issue resolved just to finish.\n", tagFinal, r.N)
	b.WriteString(jsonOnly + "\nSchema: " + schemaFinal + "\n\n")
	b.WriteString(problemBlock(st, grounding))
	fmt.Fprintf(&b, "\n## Draft v%d\n%s\n\n## Votes\n", r.N, r.Draft)
	for _, v := range r.Votes {
		if v.Error != "" {
			continue
		}
		fmt.Fprintf(&b, "- %s: %s. %s\n", v.Seat, v.Vote, v.Reason)
		for _, a := range v.Amendments {
			fmt.Fprintf(&b, "  amendment: %s\n", a.Text)
		}
		if len(v.Standing) > 0 {
			fmt.Fprintf(&b, "  standing: %s\n", strings.Join(v.Standing, ", "))
		}
	}
	fmt.Fprintf(&b, "\n## Issues (status after tallying votes)\n%s", formatIssues(st.Issues, true))
	return b.String()
}

func breakerPrompt(st *State, grounding string, allowed []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nThe council is deadlocked: major issues have not decreased. Create ONE new seat with an outside perspective (not a duplicate of the existing stances) that can break the deadlock. It enters next round. Model from: %s.\n", tagBreaker, strings.Join(allowed, ", "))
	b.WriteString(jsonOnly + "\nSchema: " + schemaBreaker + "\n\n")
	b.WriteString(problemBlock(st, grounding))
	b.WriteString("\n## Existing seats\n")
	for _, s := range st.Seats {
		if !s.Retired {
			fmt.Fprintf(&b, "- %s: %s\n", s.ID, s.Stance)
		}
	}
	fmt.Fprintf(&b, "\n## Open issues\n%s", formatIssues(st.Issues, false))
	return b.String()
}

func repairPrompt(original, reply string, verr error, schema string) string {
	if len(reply) > 6000 {
		reply = reply[:6000] + "..."
	}
	return fmt.Sprintf("%s\nYour previous reply was rejected: %v\nReply again with ONE corrected JSON object matching this schema, nothing else.\nSchema: %s\n\nYour previous reply:\n%s\n\nOriginal task (for reference):\n%s", tagRepair, verr, schema, reply, original)
}
