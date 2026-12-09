package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	cliapi "github.com/canopy-labs/featureflip-cli/internal/api"
)

const (
	prodEnvPath = envsPath + "/production"
	prodCfgPath = flagsPath + "/new-checkout/environments/production"
	togglePath  = prodCfgPath + "/toggle"
)

// flipAPI serves production with the given guards and the flag's current state.
func flipAPI(t *testing.T, enabled, confirm, reason bool) *fakeAPI {
	t.Helper()
	api := newFakeAPI(t)
	api.on("GET", prodEnvPath, 200, fmt.Sprintf(
		`{"id":"e2","key":"production","name":"Production","sortOrder":1,"requireChangeReason":%t,"requireConfirmation":%t}`, reason, confirm))
	api.on("GET", prodCfgPath, 200, fmt.Sprintf(
		`{"environmentId":"e2","environmentKey":"production","isEnabled":%t,"defaultVariationId":"v1","strategy":"SingleVariation","prerequisites":[]}`, enabled))
	api.on("POST", togglePath, 204, "")
	return api
}

func TestFlipOnChangesState(t *testing.T) {
	api := flipAPI(t, false, false, false)
	out, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	posts := api.calls("POST", togglePath)
	if len(posts) != 1 || posts[0].Body != `{"enabled":true}` {
		t.Fatalf("posts = %+v", posts)
	}
	if strings.TrimSpace(out) != "new-checkout: off → on in production" {
		t.Errorf("stdout = %q", out)
	}
}

func TestFlipOffChangesState(t *testing.T) {
	api := flipAPI(t, true, false, false)
	out, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "off", "new-checkout", "--env", "production")
	if code != 0 || api.calls("POST", togglePath)[0].Body != `{"enabled":false}` {
		t.Fatalf("exit %d", code)
	}
	if strings.TrimSpace(out) != "new-checkout: on → off in production" {
		t.Errorf("stdout = %q", out)
	}
}

func TestFlipAlreadyOnIsNoop(t *testing.T) {
	api := flipAPI(t, true, true, true) // guards must not matter for a no-op
	out, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if api.count("POST") != 0 {
		t.Error("sent a toggle for a no-op")
	}
	if strings.TrimSpace(out) != "new-checkout is already on in production" {
		t.Errorf("stdout = %q", out)
	}
}

func TestFlipNoopJSON(t *testing.T) {
	api := flipAPI(t, true, false, false)
	out, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production", "--json")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"flag": "new-checkout", "environment": "production", "previous": true, "current": true, "changed": false}
	for k, v := range want {
		if doc[k] != v {
			t.Errorf("%s = %v, want %v", k, doc[k], v)
		}
	}
}

func TestFlipChangeJSON(t *testing.T) {
	api := flipAPI(t, false, false, false)
	out, _, _ := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production", "--json")
	var doc map[string]any
	json.Unmarshal([]byte(out), &doc)
	if doc["previous"] != false || doc["current"] != true || doc["changed"] != true {
		t.Errorf("doc = %v", doc)
	}
}

func TestFlipRequiresReason(t *testing.T) {
	api := flipAPI(t, false, false, true)
	_, errOut, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if api.count("POST") != 0 {
		t.Error("sent a toggle without the required reason")
	}
	if !strings.Contains(errOut, "production requires a change reason") || !strings.Contains(errOut, "--reason") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestFlipSendsReasonHeader(t *testing.T) {
	api := flipAPI(t, false, false, true)
	_, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production", "--reason", "launch day")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := api.calls("POST", togglePath)[0].Header.Get("X-Intent-Reason"); got != "launch%20day" {
		t.Errorf("X-Intent-Reason = %q", got)
	}
}

func TestFlipServerReasonRequired(t *testing.T) {
	api := flipAPI(t, false, false, false) // setting changed between our read and the write
	api.on("POST", togglePath, 400, `{"error":"change_reason_required","message":"This environment requires a change reason.","docs_url":"d"}`)
	_, errOut, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if !strings.Contains(errOut, "--reason") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestFlipConfirmInteractiveMatches(t *testing.T) {
	api := flipAPI(t, false, true, false)
	term := &fakeTerminal{interactive: true, answers: []string{" production "}}
	_, _, code := run(t, runOpts{API: api, Env: scoped, Terminal: term}, "flags", "on", "new-checkout", "--env", "production")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(term.prompts) != 1 || term.prompts[0] != `Type "production" to turn new-checkout on: ` {
		t.Errorf("prompts = %q", term.prompts)
	}
	if api.count("POST") != 1 {
		t.Error("no toggle after a matching confirmation")
	}
}

func TestFlipConfirmInteractiveMismatch(t *testing.T) {
	api := flipAPI(t, false, true, false)
	term := &fakeTerminal{interactive: true, answers: []string{"prod"}}
	_, errOut, code := run(t, runOpts{API: api, Env: scoped, Terminal: term}, "flags", "on", "new-checkout", "--env", "production")
	if code != 6 {
		t.Fatalf("exit %d, want 6", code)
	}
	if api.count("POST") != 0 || !strings.Contains(errOut, "confirmation did not match; nothing changed") {
		t.Errorf("posts %d stderr %q", api.count("POST"), errOut)
	}
}

func TestFlipConfirmNonInteractiveNeedsYes(t *testing.T) {
	api := flipAPI(t, false, true, false)
	term := &fakeTerminal{interactive: false, answers: []string{"production"}}
	_, errOut, code := run(t, runOpts{API: api, Env: scoped, Terminal: term}, "flags", "on", "new-checkout", "--env", "production")
	if code != 6 {
		t.Fatalf("exit %d, want 6", code)
	}
	if api.count("POST") != 0 || len(term.prompts) != 0 {
		t.Error("prompted or toggled without a terminal")
	}
	if !strings.Contains(errOut, "production requires confirmation") || !strings.Contains(errOut, "--yes") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestFlipConfirmYesSkipsPrompt(t *testing.T) {
	api := flipAPI(t, false, true, false)
	term := &fakeTerminal{interactive: true}
	_, _, code := run(t, runOpts{API: api, Env: scoped, Terminal: term}, "flags", "on", "new-checkout", "--env", "production", "--yes")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(term.prompts) != 0 || api.count("POST") != 1 {
		t.Errorf("prompts %v posts %d", term.prompts, api.count("POST"))
	}
}

func TestFlipMissingEnvFlag(t *testing.T) {
	_, _, code := run(t, runOpts{Env: scoped}, "flags", "on", "new-checkout")
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}

func TestFlipRetries503(t *testing.T) {
	api := flipAPI(t, false, false, false)
	var n int32
	api.handle("POST", togglePath, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	})
	_, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 0 || n != 2 {
		t.Fatalf("exit %d after %d attempts", code, n)
	}
}

func TestFlipRetries502BecauseItSetsState(t *testing.T) {
	api := flipAPI(t, false, false, false)
	var n int32
	api.handle("POST", togglePath, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			w.WriteHeader(502)
			return
		}
		w.WriteHeader(204)
	})
	_, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 0 || n != 2 {
		t.Fatalf("exit %d after %d attempts", code, n)
	}
}

func TestFlipEscapesEnvironmentKey(t *testing.T) {
	api := newFakeAPI(t)
	api.on("GET", envsPath+"/my%20env", 200, `{"id":"e3","key":"my env","name":"Mine","sortOrder":2,"requireChangeReason":false,"requireConfirmation":false}`)
	api.on("GET", flagsPath+"/new-checkout/environments/my%20env", 200, `{"environmentId":"e3","environmentKey":"my env","isEnabled":false,"defaultVariationId":"v1","strategy":"SingleVariation","prerequisites":[]}`)
	api.on("POST", flagsPath+"/new-checkout/environments/my%20env/toggle", 204, "")
	_, errOut, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "my env")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestEmptyAndDotKeysAreUsageErrors(t *testing.T) {
	cases := [][]string{
		{"flags", "on", "new-checkout", "--env", ""},
		{"flags", "on", "new-checkout", "--env", ".."},
		{"flags", "off", "", "--env", "production"},
		{"flags", "on", ".", "--env", "production"},
		{"flags", "status", ""},
		{"flags", "get", ".."},
		{"flags", "create", ""},
		{"flags", "archive", "."},
		{"flags", "restore", ""},
		{"flags", "list", "--env", ".."},
	}
	for _, args := range cases {
		api := newFakeAPI(t)
		_, errOut, code := run(t, runOpts{API: api, Env: scoped}, args...)
		if code != 2 || api.count("GET")+api.count("POST") != 0 {
			t.Errorf("%q: exit %d, %d requests, stderr %q", args, code, api.count("GET")+api.count("POST"), errOut)
		}
	}
}

const frozenBody = `{"error":"change_frozen","message":"A change freeze covers production.","docs_url":"https://d",` +
	`"change_freeze":{"id":"f1","name":"Holiday freeze","environment_key":"production","ends_at":"2026-12-27T09:00:00Z","can_override":%t}}`

func TestFlipFrozenExplainsAndExits8(t *testing.T) {
	api := flipAPI(t, false, false, false)
	api.on("POST", togglePath, 423, fmt.Sprintf(frozenBody, true))
	_, errOut, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 8 {
		t.Fatalf("exit %d, want 8", code)
	}
	for _, want := range []string{
		`Change freeze "Holiday freeze" covers production until 2026-12-27 09:00 UTC`,
		`--break-freeze --reason "<why>"`,
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr %q lacks %q", errOut, want)
		}
	}
}

func TestFlipFrozenWithoutOverrideRight(t *testing.T) {
	api := flipAPI(t, false, false, false)
	api.on("POST", togglePath, 423, strings.Replace(fmt.Sprintf(frozenBody, false), `"2026-12-27T09:00:00Z"`, "null", 1))
	_, errOut, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 8 {
		t.Fatalf("exit %d, want 8", code)
	}
	if !strings.Contains(errOut, `covers production until it is ended`) || !strings.Contains(errOut, "Owner or Admin") ||
		strings.Contains(errOut, "--break-freeze") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestFlipFrozenJSON(t *testing.T) {
	api := flipAPI(t, false, false, false)
	api.on("POST", togglePath, 423, fmt.Sprintf(frozenBody, true))
	out, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production", "--json")
	if code != 8 {
		t.Fatalf("exit %d, want 8", code)
	}
	var doc struct {
		Error        string         `json:"error"`
		Status       int            `json:"status"`
		ChangeFreeze map[string]any `json:"change_freeze"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if doc.Error != "change_frozen" || doc.Status != 423 || doc.ChangeFreeze["name"] != "Holiday freeze" ||
		doc.ChangeFreeze["environment_key"] != "production" || doc.ChangeFreeze["can_override"] != true ||
		doc.ChangeFreeze["ends_at"] != "2026-12-27T09:00:00Z" {
		t.Errorf("doc = %s", out)
	}
}

func TestFlipBreakFreezeSendsOverride(t *testing.T) {
	api := flipAPI(t, false, false, false)
	_, _, code := run(t, runOpts{API: api, Env: scoped},
		"flags", "on", "new-checkout", "--env", "production", "--break-freeze", "--reason", "incident 42")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	h := api.calls("POST", togglePath)[0].Header
	if h.Get("X-Freeze-Override") != "true" || h.Get("X-Intent-Reason") != "incident%2042" {
		t.Errorf("headers = %v", h)
	}
}

func TestFlipWithoutBreakFreezeSendsNoOverride(t *testing.T) {
	api := flipAPI(t, false, false, false)
	run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if got := api.calls("POST", togglePath)[0].Header.Get("X-Freeze-Override"); got != "" {
		t.Errorf("X-Freeze-Override = %q", got)
	}
}

func TestFlipBreakFreezeNeedsReason(t *testing.T) {
	for _, reason := range []string{"", "   "} {
		api := flipAPI(t, false, false, false)
		_, errOut, code := run(t, runOpts{API: api, Env: scoped},
			"flags", "on", "new-checkout", "--env", "production", "--break-freeze", "--reason", reason)
		if code != 2 {
			t.Fatalf("reason %q: exit %d, want 2", reason, code)
		}
		if api.count("GET")+api.count("POST") != 0 {
			t.Errorf("reason %q: sent requests before refusing", reason)
		}
		if !strings.Contains(errOut, "--break-freeze needs --reason") {
			t.Errorf("stderr = %q", errOut)
		}
	}
}

const approvalBody = `{"error":"approval_required","message":"Changes to 'production' need an approved change request. ` +
	`Propose one with POST /api/v1/orgs/acme/projects/web/change-requests.","docs_url":"https://d",` +
	`"approval":{"environment_keys":["production"],"can_propose":%t}}`

func TestFlipApprovalRequiredExplainsAndExits9(t *testing.T) {
	api := flipAPI(t, false, false, false)
	api.on("POST", togglePath, 409, fmt.Sprintf(approvalBody, true))
	_, errOut, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 9 {
		t.Fatalf("exit %d, want 9", code)
	}
	for _, want := range []string{
		"need an approved change request",
		"production requires approval",
		"propose_flag_change",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr %q lacks %q", errOut, want)
		}
	}
}

func TestFlipApprovalRequiredForAServiceTokenNeedsAPersonalToken(t *testing.T) {
	api := flipAPI(t, false, false, false)
	api.on("POST", togglePath, 409, fmt.Sprintf(approvalBody, true))
	env := map[string]string{"FEATUREFLIP_TOKEN": "ffs_service"}
	for k, v := range scoped {
		env[k] = v
	}
	_, errOut, code := run(t, runOpts{API: api, Env: env}, "flags", "on", "new-checkout", "--env", "production")
	if code != 9 {
		t.Fatalf("exit %d, want 9", code)
	}
	if !strings.Contains(errOut, "personal access token (ffp_)") || strings.Contains(errOut, "propose_flag_change") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestFlipApprovalRequiredBypassOnly(t *testing.T) {
	api := flipAPI(t, false, false, false)
	body := strings.Replace(fmt.Sprintf(approvalBody, false), "need an approved change request. "+
		"Propose one with POST /api/v1/orgs/acme/projects/web/change-requests.",
		"need approval, and a change request can't carry this kind of change. It needs a role that can skip approval there: Admin or Owner.", 1)
	api.on("POST", togglePath, 409, body)
	_, errOut, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production")
	if code != 9 {
		t.Fatalf("exit %d, want 9", code)
	}
	if !strings.Contains(errOut, "Admin or Owner") || strings.Contains(errOut, "propose_flag_change") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestFlipApprovalRequiredJSON(t *testing.T) {
	api := flipAPI(t, false, false, false)
	api.on("POST", togglePath, 409, fmt.Sprintf(approvalBody, true))
	out, _, code := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production", "--json")
	if code != 9 {
		t.Fatalf("exit %d, want 9", code)
	}
	var doc struct {
		Error    string `json:"error"`
		Status   int    `json:"status"`
		Approval struct {
			EnvironmentKeys []string `json:"environment_keys"`
			CanPropose      *bool    `json:"can_propose"`
		} `json:"approval"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if doc.Error != "approval_required" || doc.Status != 409 || doc.Approval.CanPropose == nil || !*doc.Approval.CanPropose ||
		strings.Join(doc.Approval.EnvironmentKeys, ",") != "production" {
		t.Errorf("doc = %s", out)
	}
}

func TestApprovalHintNamesEveryEnvironment(t *testing.T) {
	got := approvalHint(&cliapi.ApprovalRequired{EnvironmentKeys: []string{"production", "eu-production"}, CanPropose: true})
	if !strings.HasPrefix(got, "production, eu-production require approval: ") {
		t.Errorf("hint = %q", got)
	}
	got = approvalHint(&cliapi.ApprovalRequired{CanPropose: true})
	if !strings.HasPrefix(got, "This change requires approval: ") {
		t.Errorf("hint without environments = %q", got)
	}
}

func TestFlipApprovalRequiredJSONPrintsNoHint(t *testing.T) {
	api := flipAPI(t, false, false, false)
	api.on("POST", togglePath, 409, fmt.Sprintf(approvalBody, true))
	_, errOut, _ := run(t, runOpts{API: api, Env: scoped}, "flags", "on", "new-checkout", "--env", "production", "--json")
	if strings.Contains(errOut, "propose_flag_change") {
		t.Errorf("stderr = %q", errOut)
	}
}
