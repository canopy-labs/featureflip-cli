package importer

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/canopy-labs/featureflip-cli/internal/api"
)

func checkPolicy(t *testing.T, ft *fakeTarget, res *Result, co CreateOptions) *PolicyReport {
	t.Helper()
	rep, err := CheckPolicy(context.Background(), ft.client(), res, testOrg, testProject, co)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestCheckPolicyReportsRefusals(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Separator: "Underscore"}
	rep := checkPolicy(t, ft, sampleResult(), CreateOptions{})
	if !rep.Checked || rep.Org != testOrg || rep.Project != testProject {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Refused) != 1 || rep.Refused[0].Key != "new-checkout" || rep.Refused[0].Violations[0].Rule != "key_separator" {
		t.Fatalf("Refused = %+v", rep.Refused)
	}
	if ft.writeCount() != 0 {
		t.Errorf("the check wrote %d times", ft.writeCount())
	}
}

func TestCheckPolicySkipsExistingAndBlockedFlags(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Separator: "Underscore", Prefixes: []string{"x_"}}
	ft.addFlag("new-checkout", "Boolean")
	res := sampleResult()
	res.Report.Add(Error, KindFlag, "theme", "test", "blocked for the test", "")
	rep := checkPolicy(t, ft, res, CreateOptions{})
	if len(rep.Refused) != 0 {
		t.Fatalf("Refused = %+v", rep.Refused)
	}
}

func TestCheckPolicyWithoutAPolicySaysSo(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	rep := checkPolicy(t, ft, sampleResult(), CreateOptions{})
	if !rep.Checked || len(rep.Refused) != 0 || rep.Note != "the project has no flag policy" {
		t.Fatalf("report = %+v", rep)
	}
}

func TestDryRunTextShowsPolicy(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Separator: "Underscore"}
	res := sampleResult()
	res.Policy = checkPolicy(t, ft, res, CreateOptions{})
	var b bytes.Buffer
	if err := res.RenderText(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Flag policy (acme/web)", "flag new-checkout: Keys in this project must use underscores, not hyphens."} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, b.String())
		}
	}

	ft.policy = &api.FlagPolicy{Separator: "Hyphen"}
	res.Policy = checkPolicy(t, ft, res, CreateOptions{})
	b.Reset()
	res.RenderText(&b)
	if !strings.Contains(b.String(), "no flag would be refused") {
		t.Errorf("output:\n%s", b.String())
	}

	res.Policy = NotChecked("no Featureflip token")
	b.Reset()
	res.RenderText(&b)
	if !strings.Contains(b.String(), "Flag policy: not checked (no Featureflip token)") {
		t.Errorf("output:\n%s", b.String())
	}
}

func TestDryRunDocumentCarriesPolicy(t *testing.T) {
	ft := newFakeTarget(t, "dev", "prod")
	ft.policy = &api.FlagPolicy{Separator: "Underscore"}
	res := sampleResult()
	if res.Document().Policy != nil {
		t.Fatal("a document without a check carries a policy")
	}
	res.Policy = checkPolicy(t, ft, res, CreateOptions{})
	doc := res.Document()
	if doc.Policy == nil || doc.Policy.Refused[0].Key != "new-checkout" {
		t.Fatalf("Policy = %+v", doc.Policy)
	}
}
