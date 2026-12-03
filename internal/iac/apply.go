package iac

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Result statuses.
const (
	Done    = "done"
	Failed  = "failed"
	Owner   = "owner"   // the owner must do it in the panel
	NotRun  = "not run" // after a failure
	Pending = "dry run"
)

// Outcome is what happened to one step.
type Outcome struct {
	Step   Step
	Status string
	Note   string
}

// Execute runs the plan one call at a time and stops at the first error.
//
// viaToken says the client signs in with an API token. A token is never more
// than an operator and can never confirm an authenticator code, so every
// change here is a step for the owner; nothing is attempted and nothing is
// worked around. With a session, a change that needs a fresh code makes the
// client ask for it at the terminal.
func Execute(ctx context.Context, api API, p *Plan, viaToken bool) ([]Outcome, error) {
	var out []Outcome
	var failure error
	for _, s := range p.Steps {
		switch {
		case failure != nil:
			out = append(out, Outcome{Step: s, Status: NotRun})
		case s.Manual != "":
			out = append(out, Outcome{Step: s, Status: Owner, Note: s.Manual})
		case viaToken:
			out = append(out, Outcome{Step: s, Status: Owner, Note: "an API token cannot make this change (it needs an administrator and a fresh authenticator code); do it in the panel or run apply with `josjis login`"})
		default:
			if err := api.Do(ctx, s.Method, s.Path, s.Body, nil); err != nil {
				failure = fmt.Errorf("%s %s: %s", s.Op, s.Target, clip(err.Error()))
				out = append(out, Outcome{Step: s, Status: Failed, Note: clip(err.Error())})
				continue
			}
			out = append(out, Outcome{Step: s, Status: Done})
		}
	}
	return out, failure
}

// WritePlan prints a plan. It never prints request bodies.
func WritePlan(w io.Writer, p *Plan, viaToken bool) {
	if p.Empty() {
		fmt.Fprintln(w, "Nothing to do: the server already matches the file.")
	}
	for _, s := range p.Steps {
		fmt.Fprintf(w, "%s %s %s\n", mark(s, viaToken), s.Op, s.Target)
		for _, d := range s.Detail {
			fmt.Fprintf(w, "      %s\n", d)
		}
		switch {
		case s.Manual != "":
			fmt.Fprintf(w, "      owner: %s\n", s.Manual)
		case viaToken:
			fmt.Fprintln(w, "      owner: an API token cannot make changes; this needs the panel")
		}
	}
	for _, k := range p.Kept {
		fmt.Fprintf(w, "= keep %s (on the server, not in the file; deleted only with --prune and only if managed)\n", k)
	}
	for _, k := range p.Untouched {
		fmt.Fprintf(w, "= untouched %s (not in the file, left as the server has them; write an empty value such as \"access\": {} or \"aliases\": [] to clear one)\n", k)
	}
	for _, k := range p.Warnings {
		fmt.Fprintf(w, "warning: %s\n", k)
	}
}

func mark(s Step, viaToken bool) string {
	switch {
	case s.Manual != "":
		return "!"
	case s.Delete:
		return "-"
	case strings.HasPrefix(s.Op, "create"):
		return "+"
	}
	return "~"
}

// WriteOutcomes prints what happened.
func WriteOutcomes(w io.Writer, out []Outcome) {
	for _, o := range out {
		fmt.Fprintf(w, "%-8s %s %s", o.Status, o.Step.Op, o.Step.Target)
		if o.Note != "" {
			fmt.Fprintf(w, "  (%s)", o.Note)
		}
		fmt.Fprintln(w)
	}
}

// Counts summarizes a plan for the last line of the output.
func (p *Plan) Counts() (calls, owner, deletes int) {
	for _, s := range p.Steps {
		switch {
		case s.Manual != "":
			owner++
		default:
			calls++
			if s.Delete {
				deletes++
			}
		}
	}
	return
}

// Weakening counts the steps that would remove a protection (a password, address rules, a rate limit).
func (p *Plan) Weakening() int {
	n := 0
	for _, s := range p.Steps {
		if s.Weakens {
			n++
		}
	}
	return n
}

// ErrNeedYes is returned when a destructive plan is run without confirmation.
var ErrNeedYes = errors.New("this plan deletes things; add --yes to confirm")

// ErrNeedYesWeaken is returned when a plan would remove protection and is run without confirmation.
var ErrNeedYesWeaken = errors.New("this plan removes protection (a password, address rules or a limit) from a site; check the plan above and add --yes to confirm. An explicit empty \"access\": {} counts as having none")
