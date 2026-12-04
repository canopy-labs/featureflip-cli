package importer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/canopy-labs/featureflip-cli/internal/api"
)

func strp(s string) *string { return &s }

func policyFlag(key string, tags ...string) *Flag {
	return &Flag{Key: key, Name: key, Description: "d", Type: Boolean, Tags: tags}
}

func checkOne(t *testing.T, pc *PolicyCheck, f *Flag, co CreateOptions) []Violation {
	t.Helper()
	vs, unchecked := pc.Check(f, co)
	if unchecked != "" {
		t.Fatalf("unchecked = %q", unchecked)
	}
	return vs
}

func wantViolations(t *testing.T, got []Violation, want ...Violation) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("violations = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("violation %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestPolicyKeySeparator(t *testing.T) {
	pc := &PolicyCheck{Policy: &api.FlagPolicy{Separator: "Hyphen"}}
	wantViolations(t, checkOne(t, pc, policyFlag("new_checkout"), CreateOptions{}),
		Violation{"key_separator", "key", "Keys in this project must use hyphens, not underscores."})
	wantViolations(t, checkOne(t, pc, policyFlag("new-checkout"), CreateOptions{}))

	pc = &PolicyCheck{Policy: &api.FlagPolicy{Separator: "Underscore"}}
	wantViolations(t, checkOne(t, pc, policyFlag("new-checkout"), CreateOptions{}),
		Violation{"key_separator", "key", "Keys in this project must use underscores, not hyphens."})
}

func TestPolicyKeyPrefix(t *testing.T) {
	pc := &PolicyCheck{Policy: &api.FlagPolicy{Prefixes: []string{"ops-", "rel-"}}}
	wantViolations(t, checkOne(t, pc, policyFlag("ops-"), CreateOptions{}),
		Violation{"key_prefix", "key", "Keys in this project must start with one of: 'ops-', 'rel-', followed by more characters."})
	wantViolations(t, checkOne(t, pc, policyFlag("ops-x"), CreateOptions{}))
}

func TestPolicyKeyPattern(t *testing.T) {
	pc := &PolicyCheck{Policy: &api.FlagPolicy{Pattern: strp("[a-z]+-[0-9]+"), PatternHelp: strp("team-number"), PatternExample: strp("web-1")}}
	wantViolations(t, checkOne(t, pc, policyFlag("web"), CreateOptions{}),
		Violation{"key_pattern", "key", "Keys in this project must match the pattern /[a-z]+-[0-9]+/. team-number Example: 'web-1'."})
	wantViolations(t, checkOne(t, pc, policyFlag("web-12"), CreateOptions{}))
	// The pattern is anchored at both ends, as the server wraps it.
	wantViolations(t, checkOne(t, pc, policyFlag("web-12-x"), CreateOptions{}),
		Violation{"key_pattern", "key", "Keys in this project must match the pattern /[a-z]+-[0-9]+/. team-number Example: 'web-1'."})
}

func TestPolicyPatternGoCannotCompile(t *testing.T) {
	pc := &PolicyCheck{Policy: &api.FlagPolicy{Pattern: strp("(?!tmp).*")}}
	vs, unchecked := pc.Check(policyFlag("tmp-x"), CreateOptions{})
	if len(vs) != 0 {
		t.Errorf("violations = %+v, want none", vs)
	}
	if !strings.Contains(unchecked, "(?!tmp).*") {
		t.Errorf("unchecked = %q", unchecked)
	}

	// .NET character-class subtraction compiles in Go with another meaning.
	pc = &PolicyCheck{Policy: &api.FlagPolicy{Pattern: strp("[a-z-[aeiou]]+")}}
	vs, unchecked = pc.Check(policyFlag("bcd"), CreateOptions{})
	if len(vs) != 0 || unchecked == "" {
		t.Errorf("subtraction: violations = %+v, unchecked = %q", vs, unchecked)
	}
}

func TestPolicyOwner(t *testing.T) {
	pol := &api.FlagPolicy{RequireOwner: true}
	wantViolations(t, checkOne(t, &PolicyCheck{Policy: pol}, policyFlag("a"), CreateOptions{}),
		Violation{"owner_required", "ownerEmail", "An owner is required. Send ownerEmail with a member's email (a flag created with an API key has no default owner)."})
	wantViolations(t, checkOne(t, &PolicyCheck{Policy: pol, DefaultOwner: true}, policyFlag("a"), CreateOptions{}))
	wantViolations(t, checkOne(t, &PolicyCheck{Policy: pol}, policyFlag("a"), CreateOptions{Owner: "a@x.com"}))
}

func TestPolicyExpiry(t *testing.T) {
	pol := &api.FlagPolicy{RequireExpiry: true}
	wantViolations(t, checkOne(t, &PolicyCheck{Policy: pol}, policyFlag("a"), CreateOptions{}),
		Violation{"expiry_required", "expiresAtUtc", "An expiry is required. Send expiresAtUtc with a date, or set isPermanent: true."})
	at := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)
	wantViolations(t, checkOne(t, &PolicyCheck{Policy: pol}, policyFlag("a"), CreateOptions{ExpiresAt: &at}))
	wantViolations(t, checkOne(t, &PolicyCheck{Policy: pol}, policyFlag("a"), CreateOptions{Permanent: true}))
	wantViolations(t, checkOne(t, &PolicyCheck{Policy: pol, DefaultLifetime: true}, policyFlag("a"), CreateOptions{}))
}

func TestPolicyTags(t *testing.T) {
	pc := &PolicyCheck{Policy: &api.FlagPolicy{RequireTags: true}}
	wantViolations(t, checkOne(t, pc, policyFlag("a"), CreateOptions{}),
		Violation{"tags_required", "tags", "At least one tag is required. Send tags with at least one tag."})
	wantViolations(t, checkOne(t, pc, policyFlag("a", " "), CreateOptions{}),
		Violation{"tags_required", "tags", "At least one tag is required. Send tags with at least one tag."})
	wantViolations(t, checkOne(t, pc, policyFlag("a"), CreateOptions{Tags: []string{"imported"}}))

	pc = &PolicyCheck{Policy: &api.FlagPolicy{AllowedTags: []string{"imported"}}}
	wantViolations(t, checkOne(t, pc, policyFlag("a", "beta", "imported", "beta"), CreateOptions{}),
		Violation{"tag_not_allowed", "tags", "Tag(s) not allowed in this project: 'beta'. Allowed tags: 'imported'."})
	pc = &PolicyCheck{Policy: &api.FlagPolicy{AllowedTags: []string{}}}
	wantViolations(t, checkOne(t, pc, policyFlag("a"), CreateOptions{Tags: []string{"x"}}),
		Violation{"tag_not_allowed", "tags", "Tag(s) not allowed in this project: 'x'. Allowed tags: (none)."})
}

func TestPolicyDescription(t *testing.T) {
	pc := &PolicyCheck{Policy: &api.FlagPolicy{RequireDescription: true}}
	f := policyFlag("a")
	f.Description = "  "
	wantViolations(t, checkOne(t, pc, f, CreateOptions{}),
		Violation{"description_required", "description", "A description is required. Send description with a sentence on what the flag controls."})
}

func TestNoPolicyChecksNothing(t *testing.T) {
	vs, unchecked := (&PolicyCheck{}).Check(policyFlag("any_KEY"), CreateOptions{})
	if vs != nil || unchecked != "" {
		t.Errorf("Check = %+v, %q", vs, unchecked)
	}
}

func TestCreateTagsMergesAndDedupes(t *testing.T) {
	got := createTags(policyFlag("a", "beta", " ", "imported"), CreateOptions{Tags: []string{"imported", "ops"}})
	if strings.Join(got, ",") != "beta,imported,ops" {
		t.Errorf("createTags = %q", got)
	}
}

func TestReadPolicy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/orgs/acme/projects/web":
			w.Write([]byte(`{"id":"p","key":"web","name":"Web","defaultFlagLifetimeDays":30,` +
				`"flagPolicy":{"separator":"Hyphen","prefixes":["ops-"],"requireDescription":false,"requireOwner":true,"requireExpiry":true,"requireTags":false,"allowedTags":null}}`))
		case "/api/v1/me":
			w.Write([]byte(`{"type":"service_token","id":"t","name":"CI"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := api.New(api.Options{BaseURL: srv.URL, Token: "t", Sleep: func(time.Duration) {}})
	pc, err := ReadPolicy(context.Background(), c, "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	if !pc.DefaultLifetime || pc.DefaultOwner {
		t.Errorf("DefaultLifetime = %v, DefaultOwner = %v", pc.DefaultLifetime, pc.DefaultOwner)
	}
	if pc.Policy == nil || pc.Policy.Separator != "Hyphen" || !pc.Policy.RequireOwner || pc.Policy.AllowedTags != nil {
		t.Errorf("Policy = %+v", pc.Policy)
	}
}

// .NET skips a POSIX "[:name:]" inside a class, so it matches something else
// than Go's ASCII class: not checked locally.
func TestPolicyPOSIXClassIsNotChecked(t *testing.T) {
	pc := &PolicyCheck{Policy: &api.FlagPolicy{Pattern: strp("[^[:digit:]]+")}}
	vs, unchecked := pc.Check(policyFlag("web1"), CreateOptions{})
	if len(vs) != 0 || unchecked == "" {
		t.Errorf("violations = %+v, unchecked = %q", vs, unchecked)
	}
}
