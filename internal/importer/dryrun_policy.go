package importer

import (
	"context"
	"fmt"
	"strings"

	"github.com/canopy-labs/featureflip-cli/internal/api"
)

// PolicyReport is what a dry run found when it checked the translation
// against the target project's flag policy.
type PolicyReport struct {
	// Checked is false when the dry run couldn't read the project; Note says
	// why.
	Checked bool   `json:"checked"`
	Org     string `json:"org,omitempty"`
	Project string `json:"project,omitempty"`
	// Note says the project has no policy, which part of it couldn't be
	// checked here, or why nothing was checked.
	Note    string        `json:"note,omitempty"`
	Refused []RefusedFlag `json:"refused"`
}

// RefusedFlag is a flag the policy would refuse to create.
type RefusedFlag struct {
	Key        string      `json:"key"`
	Violations []Violation `json:"violations"`
}

// NotChecked is the report of a dry run that couldn't read the project.
func NotChecked(why string) *PolicyReport {
	return &PolicyReport{Note: why, Refused: []RefusedFlag{}}
}

// CheckPolicy reads the target project and lists each translated flag its
// flag policy would refuse to create. A flag that already exists in the
// project, or that the report blocks, isn't created, so it isn't checked.
// It only reads.
func CheckPolicy(ctx context.Context, c *api.Client, res *Result, org, project string, co CreateOptions) (*PolicyReport, error) {
	res.Summarize()
	pc, err := ReadPolicy(ctx, c, org, project)
	if err != nil {
		return nil, err
	}
	rep := &PolicyReport{Checked: true, Org: org, Project: project, Refused: []RefusedFlag{}}
	if pc.Policy == nil {
		rep.Note = "the project has no flag policy"
		return rep, nil
	}
	flags, err := api.ListAll[api.FlagListItem](ctx, c, api.P("orgs", org, "projects", project, "flags"), nil)
	if err != nil {
		return nil, err
	}
	exists := map[string]bool{}
	for _, f := range flags {
		exists[f.Key] = true
	}
	for i := range res.Project.Flags {
		f := &res.Project.Flags[i]
		if f.Blocked || exists[f.Key] {
			continue
		}
		vs, unchecked := pc.Check(f, co)
		if rep.Note == "" {
			rep.Note = unchecked
		}
		if len(vs) > 0 {
			rep.Refused = append(rep.Refused, RefusedFlag{Key: f.Key, Violations: vs})
		}
	}
	return rep, nil
}

// render writes the report's section of the dry-run text.
func (r *PolicyReport) render(b *strings.Builder) {
	if !r.Checked {
		fmt.Fprintf(b, "\nFlag policy: not checked (%s)\n", r.Note)
		return
	}
	fmt.Fprintf(b, "\nFlag policy (%s/%s)\n", r.Org, r.Project)
	for _, f := range r.Refused {
		for _, v := range f.Violations {
			fmt.Fprintf(b, "  flag %s: %s\n", f.Key, v.Message)
		}
	}
	switch {
	case len(r.Refused) > 0:
		b.WriteString("  --apply skips these flags (and any flag that depends on one) and exits 5. Keys are never rewritten:\n" +
			"  rename the flag at the source or relax the policy. --owner, --expires-in, --permanent and --tag\n" +
			"  give every created flag what the policy requires.\n")
	case r.Note != "the project has no flag policy":
		b.WriteString("  no flag would be refused\n")
	}
	if r.Note != "" {
		fmt.Fprintf(b, "  %s\n", r.Note)
	}
}
