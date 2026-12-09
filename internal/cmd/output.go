package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/canopy-labs/featureflip-cli/internal/api"
	"github.com/canopy-labs/featureflip-cli/internal/importer"
)

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// table prints rows under upper-case headers in aligned columns.
func table(w io.Writer, headers []string, rows [][]string) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	upper := make([]string, len(headers))
	for i, h := range headers {
		upper[i] = strings.ToUpper(h)
	}
	fmt.Fprintln(tw, strings.Join(upper, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	return tw.Flush()
}

// useColor reports whether ON/OFF may be colored: stdout (where the color
// goes) is a terminal, and neither --no-color nor NO_COLOR asked for plain text.
func useColor(env Env, g *globals) bool {
	return !g.noColor && env.Getenv("NO_COLOR") == "" && env.StdoutTTY
}

// onOff renders an enabled state, green/dim on a color terminal.
func onOff(env Env, g *globals, enabled bool) string {
	if !useColor(env, g) {
		if enabled {
			return "on"
		}
		return "off"
	}
	if enabled {
		return "\x1b[32mon\x1b[0m"
	}
	return "\x1b[2moff\x1b[0m"
}

const notFoundHint = "This can also mean the public API isn't enabled for the organization, " +
	"or a service token isn't scoped to this project."

// renderError writes a failed run's error: a JSON document on stdout with
// --json (so a script reads one stream), otherwise lines on stderr.
func renderError(env Env, g *globals, err error) {
	var apiErr *api.Error
	isAPI := errors.As(err, &apiErr)

	if g.json {
		doc := map[string]any{"error": errorCode(err), "message": err.Error(), "status": nil}
		if isAPI {
			doc["status"] = apiErr.Status
			if apiErr.DocsURL != "" {
				doc["docs_url"] = apiErr.DocsURL
			}
			if len(apiErr.Fields) > 0 {
				doc["fields"] = apiErr.Fields
			}
			if len(apiErr.DidYouMean) > 0 {
				doc["did_you_mean"] = apiErr.DidYouMean
			}
			if apiErr.RetryAfter != nil {
				doc["retry_after"] = *apiErr.RetryAfter
			}
			if len(apiErr.PlanLimit) > 0 && string(apiErr.PlanLimit) != "null" {
				doc["plan_limit"] = apiErr.PlanLimit
			}
			if apiErr.ChangeFreeze != nil {
				doc["change_freeze"] = apiErr.ChangeFreeze
			}
			if apiErr.Approval != nil {
				doc["approval"] = apiErr.Approval
			}
		}
		// An import that failed part way says what it wrote: the same target
		// the success document carries, with each step's done and created.
		var applyErr *importer.ApplyError
		if errors.As(err, &applyErr) && applyErr.Plan != nil {
			doc["target"] = applyErr.Plan
		}
		var refusedErr *importer.RefusedError
		if errors.As(err, &refusedErr) && refusedErr.Plan != nil {
			doc["target"] = refusedErr.Plan
		}
		printJSON(env.Out, doc)
		return
	}

	fmt.Fprintf(env.Err, "Error: %s\n", err)
	if !isAPI {
		return
	}
	fields := make([]string, 0, len(apiErr.Fields))
	for f := range apiErr.Fields {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	for _, f := range fields {
		fmt.Fprintf(env.Err, "  %s: %s\n", f, strings.Join(apiErr.Fields[f], "; "))
	}
	if len(apiErr.DidYouMean) > 0 {
		fmt.Fprintf(env.Err, "Did you mean: %s\n", strings.Join(apiErr.DidYouMean, ", "))
	}
	if apiErr.Status == 404 {
		fmt.Fprintln(env.Err, notFoundHint)
	}
	if f := apiErr.ChangeFreeze; f != nil {
		fmt.Fprintln(env.Err, freezeHint(f))
	}
	if a := apiErr.Approval; a != nil && a.CanPropose {
		if apiErr.ServiceToken {
			// can_propose describes the change, not the caller: a service
			// token can't open a change request.
			fmt.Fprintln(env.Err, serviceTokenApprovalHint)
		} else {
			fmt.Fprintln(env.Err, approvalHint(a))
		}
	}
}

// serviceTokenApprovalHint replaces approvalHint for a service token, which
// can't open a change request.
const serviceTokenApprovalHint = "A change request could carry this change, but FEATUREFLIP_TOKEN is a service " +
	"token (ffs_), which can't open one. Propose it with a personal access token (ffp_), or ask someone who has one."

// approvalHint says where to propose a write that needs approval. A write no
// change request can carry gets none: the API's message already names the
// role that can make it.
func approvalHint(a *api.ApprovalRequired) string {
	envs, verb := strings.Join(a.EnvironmentKeys, ", "), "requires"
	switch {
	case len(a.EnvironmentKeys) == 0:
		envs = "This change"
	case len(a.EnvironmentKeys) > 1:
		verb = "require"
	}
	return fmt.Sprintf("%s %s approval: propose the change as a change request in the dashboard, "+
		"or with the Featureflip MCP server's propose_flag_change tool.", envs, verb)
}

// freezeHint names the freeze that refused a write and the way past it, if
// the caller has one.
func freezeHint(f *api.ChangeFreeze) string {
	until := "until it is ended"
	if f.EndsAt != nil {
		until = "until " + *f.EndsAt
		if t, err := time.Parse(time.RFC3339Nano, *f.EndsAt); err == nil {
			until = "until " + t.UTC().Format("2006-01-02 15:04") + " UTC"
		}
	}
	msg := fmt.Sprintf("Change freeze %q covers %s %s.", f.Name, f.EnvironmentKey, until)
	if f.CanOverride {
		return msg + ` To break it for this one change, re-run with --break-freeze --reason "<why>".`
	}
	return msg + " Your token can't break it: ask an Owner or Admin to make the change, or to end the freeze."
}

// errorCode is the machine-readable "error" value for --json output.
func errorCode(err error) string {
	var apiErr *api.Error
	switch {
	case errors.As(err, &apiErr):
		return apiErr.Code
	case errors.Is(err, api.ErrNoToken):
		return "no_token"
	case errors.As(err, new(UsageError)):
		return "usage"
	case errors.As(err, new(ConfirmError)):
		return "confirmation_required"
	case errors.As(err, new(authError)):
		return "unauthorized"
	case errors.As(err, new(driftError)):
		return "drift"
	case errors.As(err, new(*importer.LimitError)):
		return "plan_limit_reached"
	case errors.As(err, new(*importer.RefusedError)):
		return "flag_policy_violation"
	case errors.As(err, new(importer.OptionError)):
		return "usage"
	case errors.As(err, new(sourceKeyError)):
		return "unauthorized"
	}
	return "unexpected"
}
