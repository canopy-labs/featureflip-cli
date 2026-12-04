package importer

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/canopy-labs/featureflip-cli/internal/api"
)

// CreateOptions is what every flag an import creates is sent with, besides
// what the source gives it.
type CreateOptions struct {
	// Owner is a member's email; empty sends none.
	Owner string
	// ExpiresAt is the expiry; nil sends none.
	ExpiresAt *time.Time
	// Permanent marks the flags as never expiring.
	Permanent bool
	// Tags are added to each flag's source tags.
	Tags []string
}

// Violation is one flag-policy rule a flag breaks, in the server's words.
type Violation struct {
	Rule    string `json:"rule"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// PolicyCheck predicts whether the target project accepts a created flag. It
// mirrors the server's own check, rule for rule and message for message.
type PolicyCheck struct {
	// Policy is nil when the project has none.
	Policy *api.FlagPolicy
	// DefaultLifetime is true when the project gives a flag created without
	// an expiry one of its own.
	DefaultLifetime bool
	// DefaultOwner is true when the token is a member's: the server makes
	// that member the owner of a flag created without one.
	DefaultOwner bool
}

// ReadPolicy reads the project's policy and default lifetime, and whose
// token this is.
func ReadPolicy(ctx context.Context, c *api.Client, org, project string) (*PolicyCheck, error) {
	var p api.Project
	if err := c.Do(ctx, "GET", api.P("orgs", org, "projects", project), api.Request{}, &p); err != nil {
		return nil, err
	}
	var me api.Me
	if err := c.Do(ctx, "GET", api.P("me"), api.Request{}, &me); err != nil {
		return nil, err
	}
	return &PolicyCheck{
		Policy:          p.FlagPolicy,
		DefaultLifetime: p.DefaultFlagLifetimeDays != nil,
		DefaultOwner:    me.Type == "user",
	}, nil
}

// Check returns the rules f breaks if it is created with co. unchecked is
// non-empty when the key pattern can't be checked here; the server still
// checks it when the flag is created.
func (pc *PolicyCheck) Check(f *Flag, co CreateOptions) (vs []Violation, unchecked string) {
	pol := pc.Policy
	if pol == nil {
		return nil, ""
	}
	key := f.Key

	var bad string
	switch pol.Separator {
	case "Hyphen":
		bad = "_"
	case "Underscore":
		bad = "-"
	}
	if bad != "" && strings.Contains(key, bad) {
		want := "hyphens, not underscores"
		if pol.Separator == "Underscore" {
			want = "underscores, not hyphens"
		}
		vs = append(vs, Violation{"key_separator", "key", "Keys in this project must use " + want + "."})
	}

	if len(pol.Prefixes) > 0 {
		ok := false
		quoted := make([]string, len(pol.Prefixes))
		for i, p := range pol.Prefixes {
			quoted[i] = "'" + p + "'"
			if len(key) > len(p) && strings.HasPrefix(key, p) {
				ok = true
			}
		}
		if !ok {
			vs = append(vs, Violation{"key_prefix", "key",
				"Keys in this project must start with one of: " + strings.Join(quoted, ", ") + ", followed by more characters."})
		}
	}

	if pol.Pattern != nil && *pol.Pattern != "" {
		pattern := *pol.Pattern
		re, err := compilePattern(pattern)
		switch {
		case err != nil:
			unchecked = fmt.Sprintf("the key pattern /%s/ uses syntax this CLI can't check; Featureflip checks it when the flag is created", pattern)
		case !re.MatchString(key):
			msg := fmt.Sprintf("Keys in this project must match the pattern /%s/.", pattern)
			if pol.PatternHelp != nil && strings.TrimSpace(*pol.PatternHelp) != "" {
				msg += " " + *pol.PatternHelp
			}
			if pol.PatternExample != nil && strings.TrimSpace(*pol.PatternExample) != "" {
				msg += " Example: '" + *pol.PatternExample + "'."
			}
			vs = append(vs, Violation{"key_pattern", "key", msg})
		}
	}

	if pol.RequireDescription && strings.TrimSpace(f.Description) == "" {
		vs = append(vs, Violation{"description_required", "description",
			"A description is required. Send description with a sentence on what the flag controls."})
	}
	if pol.RequireOwner && co.Owner == "" && !pc.DefaultOwner {
		vs = append(vs, Violation{"owner_required", "ownerEmail",
			"An owner is required. Send ownerEmail with a member's email (a flag created with an API key has no default owner)."})
	}
	if pol.RequireExpiry && co.ExpiresAt == nil && !co.Permanent && !pc.DefaultLifetime {
		vs = append(vs, Violation{"expiry_required", "expiresAtUtc",
			"An expiry is required. Send expiresAtUtc with a date, or set isPermanent: true."})
	}

	tags := createTags(f, co)
	if pol.RequireTags && len(tags) == 0 {
		vs = append(vs, Violation{"tags_required", "tags", "At least one tag is required. Send tags with at least one tag."})
	}
	if pol.AllowedTags != nil {
		allowed := map[string]bool{}
		quoted := make([]string, len(pol.AllowedTags))
		for i, t := range pol.AllowedTags {
			allowed[t] = true
			quoted[i] = "'" + t + "'"
		}
		var rejected []string
		for _, t := range tags {
			if !allowed[t] {
				rejected = append(rejected, "'"+t+"'")
			}
		}
		if len(rejected) > 0 {
			list := "(none)"
			if len(quoted) > 0 {
				list = strings.Join(quoted, ", ")
			}
			vs = append(vs, Violation{"tag_not_allowed", "tags",
				"Tag(s) not allowed in this project: " + strings.Join(rejected, ", ") + ". Allowed tags: " + list + "."})
		}
	}
	return vs, unchecked
}

// compilePattern compiles a key pattern the way the server anchors it. Go's
// regexp lacks some .NET syntax (lookarounds, backreferences). Two class
// forms compile in both but mean different things: .NET's character-class
// subtraction ("[a-z-[aeiou]]"), and a POSIX class ("[[:digit:]]"), which
// .NET skips. Both are reported as errors rather than checked with a
// different meaning.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	if hasDivergentClass(pattern) {
		return nil, fmt.Errorf("a character class Go and .NET read differently")
	}
	return regexp.Compile(`^(?:` + pattern + `)\z`)
}

// hasDivergentClass reports whether "-[" or "[:" appears inside a character
// class.
func hasDivergentClass(pattern string) bool {
	inClass := false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '\\':
			i++ // skip the escaped character
		case !inClass && c == '[':
			inClass = true
			// A ']' first in the class (after an optional '^') is literal.
			if i+1 < len(pattern) && pattern[i+1] == '^' {
				i++
			}
			if i+1 < len(pattern) && pattern[i+1] == ']' {
				i++
			}
		case inClass && c == ']':
			inClass = false
		case inClass && c == '-' && i+1 < len(pattern) && pattern[i+1] == '[':
			return true
		case inClass && c == '[' && i+1 < len(pattern) && pattern[i+1] == ':':
			return true
		}
	}
	return false
}

// createTags is the tags a created flag is sent: its source tags, then the
// import's own, trimmed, without blanks or repeats.
func createTags(f *Flag, co CreateOptions) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range [][]string{f.Tags, co.Tags} {
		for _, t := range list {
			t = strings.TrimSpace(t)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}
