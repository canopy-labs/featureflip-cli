package importer

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/canopy-labs/featureflip-cli/internal/api"
	"github.com/canopy-labs/featureflip-cli/internal/exitcode"
)

// applyRefused applies a plan that must end in a RefusedError.
func applyRefused(t *testing.T, ft *fakeTarget, p *Plan) *RefusedError {
	t.Helper()
	err := p.Apply(context.Background(), ft.client(), nil)
	var re *RefusedError
	if !errors.As(err, &re) {
		t.Fatalf("Apply err = %v, want a RefusedError", err)
	}
	if exitcode.Classify(err) != exitcode.Rejected {
		t.Errorf("exit = %d, want %d", exitcode.Classify(err), exitcode.Rejected)
	}
	return re
}

func createdFlag(ft *fakeTarget, key string) bool {
	_, ok := ft.flags[key]
	return ok
}

func TestPlanRefusesFlagsThePolicyWould(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Separator: "Underscore"}
	p := plan(t, ft, sampleResult(), ApplyOptions{})
	st := stepFor(p, KindFlag, "new-checkout")
	if st.Action != ActRefused || len(st.Violations) != 1 || st.Violations[0].Rule != "key_separator" {
		t.Fatalf("new-checkout = %+v", st)
	}
	if a := stepFor(p, KindFlag, "theme").Action; a != ActCreate {
		t.Fatalf("theme = %s", a)
	}
	re := applyRefused(t, ft, p)
	if strings.Join(re.Keys, ",") != "new-checkout" {
		t.Errorf("Keys = %v", re.Keys)
	}
	if _, sent := ft.createBodies["new-checkout"]; sent || createdFlag(ft, "new-checkout") {
		t.Error("new-checkout was sent to the API")
	}
	if !createdFlag(ft, "theme") {
		t.Error("theme was not created")
	}
	if !strings.Contains(re.Error(), "refused 1 flag") {
		t.Errorf("Error() = %q", re.Error())
	}
}

func TestPlanDoesNotRefuseAnExistingFlag(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	apply(t, ft, sampleResult(), ApplyOptions{})
	ft.policy = &api.FlagPolicy{Separator: "Underscore"}
	p := plan(t, ft, sampleResult(), ApplyOptions{})
	if a := stepFor(p, KindFlag, "new-checkout").Action; a != ActUnchanged {
		t.Fatalf("new-checkout = %s, want unchanged", a)
	}
}

// onlyDependentAndParent is a pattern that refuses root and nothing else.
var onlyDependentAndParent = &api.FlagPolicy{Pattern: strp("dependent|parent")}

func TestPlanBlocksDependentsOfARefusedFlag(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = onlyDependentAndParent
	p := plan(t, ft, chainResult(), ApplyOptions{})
	if a := stepFor(p, KindFlag, "root").Action; a != ActRefused {
		t.Fatalf("root = %s", a)
	}
	for _, key := range []string{"parent", "dependent"} {
		st := stepFor(p, KindFlag, key)
		if st.Action != ActBlocked {
			t.Fatalf("%s = %+v", key, st)
		}
	}
	if why := stepFor(p, KindFlag, "parent").Why; !strings.Contains(why, "root is refused by the project's flag policy") {
		t.Errorf("parent why = %q", why)
	}
	applyRefused(t, ft, p)
	if len(ft.createBodies) != 0 {
		t.Errorf("creates sent: %v", ft.createBodies)
	}
}

func TestApplyContinuesPastAServer422(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	v := api.PolicyViolation{Rule: "owner_required", Field: "ownerEmail", Message: "An owner is required."}
	ft.refuse["new-checkout"] = []api.PolicyViolation{v}
	p := plan(t, ft, sampleResult(), ApplyOptions{})
	re := applyRefused(t, ft, p)
	st := stepFor(p, KindFlag, "new-checkout")
	if st.Action != ActRefused || len(st.Violations) != 1 || st.Violations[0] != (Violation{v.Rule, v.Field, v.Message}) {
		t.Fatalf("new-checkout = %+v", st)
	}
	if st.Done || st.Created {
		t.Errorf("new-checkout done=%v created=%v", st.Done, st.Created)
	}
	if !createdFlag(ft, "theme") || !stepFor(p, KindFlag, "theme").Done {
		t.Error("theme was not created")
	}
	if strings.Join(re.Keys, ",") != "new-checkout" {
		t.Errorf("Keys = %v", re.Keys)
	}
}

func TestApplyBlocksDependentsAfterAServer422(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.refuse["root"] = []api.PolicyViolation{{Rule: "owner_required", Field: "ownerEmail", Message: "An owner is required."}}
	p := plan(t, ft, chainResult(), ApplyOptions{})
	applyRefused(t, ft, p)
	for _, key := range []string{"parent", "dependent"} {
		if _, sent := ft.createBodies[key]; sent {
			t.Errorf("%s was sent to the API", key)
		}
		if st := stepFor(p, KindFlag, key); st.Action != ActBlocked || !strings.Contains(st.Why, "prerequisite") {
			t.Errorf("%s = %+v", key, st)
		}
	}
}

func TestAServer422WithoutViolationsKeepsItsMessage(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.refuse["theme"] = nil
	p := plan(t, ft, sampleResult(), ApplyOptions{})
	applyRefused(t, ft, p)
	st := stepFor(p, KindFlag, "theme")
	if len(st.Violations) != 1 || st.Violations[0].Rule != "flag_policy_violation" || st.Violations[0].Message == "" {
		t.Fatalf("theme = %+v", st.Violations)
	}
}

func TestCreateSendsOwnerExpiryAndTags(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	at := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)
	apply(t, ft, sampleResult(), ApplyOptions{CreateOptions: CreateOptions{Owner: "a@x.com", ExpiresAt: &at, Tags: []string{"imported"}}})
	body := ft.createBodies["theme"]
	for _, want := range []string{`"ownerEmail":"a@x.com"`, `"expiresAtUtc":"2030-01-02T00:00:00Z"`, `"tags":["imported"]`} {
		if !strings.Contains(body, want) {
			t.Errorf("create body %s lacks %s", body, want)
		}
	}
	if strings.Contains(body, "isPermanent") {
		t.Errorf("create body %s sends isPermanent", body)
	}

	ft = newFakeTarget(t, "dev", "prod")
	apply(t, ft, sampleResult(), ApplyOptions{CreateOptions: CreateOptions{Permanent: true}})
	body = ft.createBodies["theme"]
	if !strings.Contains(body, `"isPermanent":true`) || strings.Contains(body, "expiresAtUtc") || strings.Contains(body, "ownerEmail") {
		t.Errorf("create body = %s", body)
	}
}

func TestServiceTokenOwnerPolicy(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.meType = "service_token"
	ft.policy = &api.FlagPolicy{RequireOwner: true}
	p := plan(t, ft, sampleResult(), ApplyOptions{})
	for _, key := range []string{"new-checkout", "theme"} {
		if a := stepFor(p, KindFlag, key).Action; a != ActRefused {
			t.Errorf("%s = %s, want refused", key, a)
		}
	}
	p = apply(t, ft, sampleResult(), ApplyOptions{CreateOptions: CreateOptions{Owner: "a@x.com"}})
	for _, key := range []string{"new-checkout", "theme"} {
		if !createdFlag(ft, key) {
			t.Errorf("%s was not created", key)
		}
	}

	// A member's token owns what it creates.
	ft = newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{RequireOwner: true}
	apply(t, ft, sampleResult(), ApplyOptions{})
}

func TestUncheckedPatternIsNotedNotRefused(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Pattern: strp("(?!tmp).*")}
	p := apply(t, ft, sampleResult(), ApplyOptions{})
	if !strings.Contains(p.PolicyUnchecked, "(?!tmp).*") {
		t.Errorf("PolicyUnchecked = %q", p.PolicyUnchecked)
	}
	var b bytes.Buffer
	sampleResult().RenderApplied(&b, p)
	if !strings.Contains(b.String(), "(?!tmp).*") {
		t.Errorf("output lacks the unchecked note:\n%s", b.String())
	}
}

func TestRenderAppliedListsRefusedFlags(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Separator: "Underscore"}
	res := sampleResult()
	p := plan(t, ft, res, ApplyOptions{})
	applyRefused(t, ft, p)
	var b bytes.Buffer
	if err := res.RenderApplied(&b, p); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"Refused by the flag policy",
		"flag new-checkout: Keys in this project must use underscores, not hyphens.",
		"1 refused by the flag policy",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A flag the plan blocks for its prerequisite is blocked, not refused, even
// when its key breaks the policy: renaming it wouldn't let it in.
func TestABlockedFlagIsNotAlsoRefused(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Pattern: strp("root|dependent")}
	res := chainResult()
	res.Report.Add(Error, KindFlag, "root", "test", "blocked for the test", "")
	p := plan(t, ft, res, ApplyOptions{})
	for _, key := range []string{"parent", "dependent"} {
		if a := stepFor(p, KindFlag, key).Action; a != ActBlocked {
			t.Errorf("%s = %s, want blocked", key, a)
		}
	}
	if err := p.Apply(context.Background(), ft.client(), nil); err != nil {
		t.Errorf("Apply err = %v", err)
	}
}
