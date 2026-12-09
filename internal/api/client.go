// Package api is a small client for the Featureflip public API (/api/v1),
// covering only the routes the CLI calls.
package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/canopy-labs/featureflip-cli/internal/exitcode"
	"github.com/canopy-labs/featureflip-cli/internal/version"
)

// Gateway statuses a rolling deploy produces while pods drain. A 503 is what
// the gateway answers when it cannot reach a pod at all, so the request never
// ran and is safe to send again whatever its method.
var (
	backoffs          = []time.Duration{250 * time.Millisecond, time.Second}
	transientStatuses = map[int]bool{502: true, 503: true, 504: true}
)

// maxRetryAfter is the longest rate-limit wait the CLI sits through by itself.
const maxRetryAfter = 10 * time.Second

// RateLimitPolicy is how long, and how often, a client waits out a 429. The
// default suits one interactive command: a single wait of at most 10s. A bulk
// writer such as an import sets a patient policy instead.
type RateLimitPolicy struct {
	// MaxWait is the longest Retry-After the client waits out.
	MaxWait time.Duration
	// Retries is how many waits one request may take.
	Retries int
	// OnWait, when set, is told about each wait before it starts.
	OnWait func(time.Duration)
}

type Options struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
	// Sleep replaces the client's waits between retries (tests record them).
	// Unset, a wait ends early when the request's context is cancelled.
	Sleep func(time.Duration)
	// RateLimit overrides the default rate-limit policy when set.
	RateLimit *RateLimitPolicy
}

type Client struct {
	baseURL   string
	token     string
	http      *http.Client
	wait      func(context.Context, time.Duration) error
	rateLimit RateLimitPolicy
}

func New(o Options) *Client {
	hc := o.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	wait := waitContext
	if sleep := o.Sleep; sleep != nil {
		wait = func(ctx context.Context, d time.Duration) error {
			sleep(d)
			return ctx.Err()
		}
	}
	policy := RateLimitPolicy{MaxWait: maxRetryAfter, Retries: 1}
	if o.RateLimit != nil {
		policy = *o.RateLimit
	}
	return &Client{
		baseURL:   strings.TrimRight(o.BaseURL, "/"),
		token:     o.Token,
		http:      hc,
		wait:      wait,
		rateLimit: policy,
	}
}

// waitContext waits d, or until ctx is done, so Ctrl-C during a rate-limit
// wait stops the command instead of sleeping out the server's Retry-After.
func waitContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Path is a route under /api/v1, one element per segment. Segments are
// escaped individually, so a key containing "/" or "%" stays one segment.
type Path []string

func P(segments ...string) Path { return Path(segments) }

func (p Path) String() string {
	escaped := make([]string, len(p))
	for i, s := range p {
		escaped[i] = url.PathEscape(s)
	}
	return "/api/v1/" + strings.Join(escaped, "/")
}

type Request struct {
	Query          url.Values
	Body           any
	IdempotencyKey string
	// Reason is sent as X-Intent-Reason, the change reason environments can require.
	Reason string
	// Replayable marks a POST that is safe to send twice (it sets state rather
	// than creating something), so it retries like a GET.
	Replayable bool
	// FreezeOverride sends X-Freeze-Override: true, which lets an Owner or
	// Admin break an active change freeze for this one request. The server
	// requires a Reason with it.
	FreezeOverride bool
}

// ChangeFreeze is the window behind a 423 change_frozen error.
type ChangeFreeze struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	EnvironmentKey string  `json:"environment_key"`
	EndsAt         *string `json:"ends_at"` // RFC 3339 UTC; nil for an open-ended freeze
	CanOverride    bool    `json:"can_override"`
}

// ApprovalRequired is the refusal behind a 409 approval_required error: the
// environments that require approval, and whether a change request can carry
// the refused write. When it can't, only a role that may skip approval there
// can make the change, and the error's message names that role.
type ApprovalRequired struct {
	EnvironmentKeys []string `json:"environment_keys"`
	CanPropose      bool     `json:"can_propose"`
}

// Error is a non-2xx response, decoded from the API's error envelope when
// there is one.
type Error struct {
	Status      int
	Code        string
	Message     string
	DocsURL     string
	Fields      map[string][]string
	DidYouMean  []string
	RetryAfter  *int
	PlanLimit   json.RawMessage
	NextActions json.RawMessage
	// ChangeFreeze names the freeze that refused a 423 change_frozen write.
	ChangeFreeze *ChangeFreeze
	// Approval is the refusal behind a 409 approval_required write.
	Approval *ApprovalRequired
	// PolicyViolations are the rules a 422 flag_policy_violation broke.
	PolicyViolations []PolicyViolation
	// Wait is how long the server asked us to wait before retrying (429).
	Wait time.Duration
	// ServiceToken says the request was made with a service token (ffs_),
	// which acts for no one, so it can't open a change request.
	ServiceToken bool
}

func (e *Error) Error() string {
	msg := e.Message
	if e.Status == http.StatusTooManyRequests && e.Wait > 0 {
		if msg == "" {
			msg = "rate limited by the Featureflip API"
		}
		msg = fmt.Sprintf("%s (retry after %s)", msg, e.Wait)
	}
	return msg
}

// ExitCode maps the error onto the CLI's exit codes. The envelope's error
// code is checked first: a plan limit arrives as a 403 but is a refusal, not
// an authentication problem.
func (e *Error) ExitCode() int {
	switch e.Code {
	case "plan_limit_reached":
		return exitcode.Rejected
	case "change_reason_required":
		return exitcode.Usage
	case "change_frozen":
		return exitcode.Frozen
	case "approval_required":
		return exitcode.Approval
	}
	switch e.Status {
	case 401, 403:
		return exitcode.Auth
	case 404:
		return exitcode.NotFound
	case 400, 409, 412, 422:
		return exitcode.Rejected
	case 423:
		return exitcode.Frozen
	}
	return exitcode.Unexpected
}

type envelope struct {
	Error        string              `json:"error"`
	Message      string              `json:"message"`
	DocsURL      string              `json:"docs_url"`
	Fields       map[string][]string `json:"fields"`
	RetryAfter   *int                `json:"retry_after"`
	DidYouMean   []string            `json:"did_you_mean"`
	PlanLimit    json.RawMessage     `json:"plan_limit"`
	NextActions  json.RawMessage     `json:"next_actions"`
	ChangeFreeze *ChangeFreeze       `json:"change_freeze"`
	Approval     *ApprovalRequired   `json:"approval"`
	// PolicyViolations is set on a 422 flag_policy_violation.
	PolicyViolations []PolicyViolation `json:"policy_violations"`
}

type noTokenError struct{}

func (noTokenError) Error() string {
	return `no token: set FEATUREFLIP_TOKEN or run "featureflip login"`
}
func (noTokenError) ExitCode() int { return exitcode.Auth }

// ErrNoToken is returned when no token is configured anywhere.
var ErrNoToken error = noTokenError{}

// Do sends one API request, retrying where that is safe, and decodes a 2xx
// JSON body into out (if out is non-nil and the response has a body).
func (c *Client) Do(ctx context.Context, method string, path Path, req Request, out any) error {
	target := c.baseURL + path.String()
	if len(req.Query) > 0 {
		target += "?" + req.Query.Encode()
	}

	var body []byte
	if req.Body != nil {
		var err error
		if body, err = json.Marshal(req.Body); err != nil {
			return err
		}
	}

	replayable := req.Replayable || req.IdempotencyKey != "" ||
		method == http.MethodGet || method == http.MethodHead ||
		method == http.MethodPut || method == http.MethodDelete

	rateLimitWaits := 0
	for attempt := 0; ; attempt++ {
		retriesLeft := attempt < len(backoffs)
		resp, err := c.send(ctx, method, target, body, req)
		if err != nil {
			if ctx.Err() != nil || !replayable || !retriesLeft {
				return err
			}
			if err := c.wait(ctx, backoffs[attempt]); err != nil {
				return err
			}
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			apiErr := decodeError(resp, path)
			if rateLimitWaits < c.rateLimit.Retries && apiErr.Wait > 0 && apiErr.Wait <= c.rateLimit.MaxWait {
				rateLimitWaits++
				if c.rateLimit.OnWait != nil {
					c.rateLimit.OnWait(apiErr.Wait)
				}
				if err := c.wait(ctx, apiErr.Wait); err != nil {
					return err
				}
				attempt-- // a rate-limit wait doesn't spend the 5xx retry budget
				continue
			}
			return apiErr
		}

		retryable := transientStatuses[resp.StatusCode]
		if !replayable {
			retryable = resp.StatusCode == http.StatusServiceUnavailable
		}
		if retryable && retriesLeft {
			drain(resp)
			if err := c.wait(ctx, backoffs[attempt]); err != nil {
				return err
			}
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			apiErr := decodeError(resp, path)
			apiErr.ServiceToken = strings.HasPrefix(c.token, "ffs_")
			return apiErr
		}
		defer resp.Body.Close()
		if out == nil || resp.StatusCode == http.StatusNoContent {
			return nil
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
}

func (c *Client) send(ctx context.Context, method, target string, body []byte, req Request) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	r, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", version.UserAgent())
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if req.IdempotencyKey != "" {
		r.Header.Set("Idempotency-Key", req.IdempotencyKey)
	}
	if strings.TrimSpace(req.Reason) != "" {
		r.Header.Set("X-Intent-Reason", encodeURIComponent(req.Reason))
	}
	if req.FreezeOverride {
		r.Header.Set("X-Freeze-Override", "true")
	}
	return c.http.Do(r)
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}

func decodeError(resp *http.Response, path Path) *Error {
	defer drain(resp)
	e := &Error{Status: resp.StatusCode}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env envelope
	if json.Unmarshal(raw, &env) == nil && env.Error != "" {
		e.Code, e.Message, e.DocsURL = env.Error, env.Message, env.DocsURL
		e.Fields, e.DidYouMean, e.RetryAfter = env.Fields, env.DidYouMean, env.RetryAfter
		e.PlanLimit, e.NextActions, e.ChangeFreeze = env.PlanLimit, env.NextActions, env.ChangeFreeze
		e.PolicyViolations = env.PolicyViolations
		e.Approval = env.Approval
	} else {
		e.Code = fmt.Sprintf("http_%d", resp.StatusCode)
		e.Message = fmt.Sprintf("HTTP %d from %s", resp.StatusCode, path.String())
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
			e.Wait = time.Duration(s) * time.Second
		} else if e.RetryAfter != nil {
			e.Wait = time.Duration(*e.RetryAfter) * time.Second
		}
	}
	return e
}

// encodeURIComponent matches JavaScript's function of the same name, which is
// how the server expects the change reason to be encoded.
func encodeURIComponent(s string) string {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if strings.IndexByte(unreserved, ch) >= 0 {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

// NewIdempotencyKey returns a random version-4 UUID.
func NewIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
