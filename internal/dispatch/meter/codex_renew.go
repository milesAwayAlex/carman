package meter

// A refusal of the plan's sign-in by the plan's host (ADR 0155):
// the renewal beside the proxy (deploy/agent/codex-credential)
// renews only inside its margin, two days before the token runs out, so a
// token the host stops taking before then (2026-12-15: for hours, while the
// refresh token still stood) is renewed by nobody. The meter, which sees
// the host's answers, asks the renewal to renew at once, as Codex itself
// does on a 401 (its auth manager's unauthorized recovery): once in Every
// at most, by a file in a directory the two containers share and that
// holds no token. What follows is recorded; the owner is told when the
// renewed token is refused too, once a row of refusals (a refused renewal
// is told by the renewal itself, ADR 0148), and when the renewal gives no
// other token within a while of the ask (ADR 0169: a
// renewal that does not read the ask, or is not running, says nothing).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TypeCodexRefresh records a change or a step of a sign-in refusal
// (asked: the renewal was asked to renew; renewed: the sign-in changed;
// passed: a request passed again with the renewed token or the same),
// and TypeCodexRefused the host's
// refusal of a token the renewal gave after the meter's ask: the one the
// owner is told of (the notices' TypeCodexRefused); TypeCodexUnanswered
// an ask after which the token stayed the one refused (the notices'
// TypeCodexUnanswered).
const (
	TypeCodexRefresh    = "model.codex.refresh"
	TypeCodexRefused    = "model.codex.refused"
	TypeCodexUnanswered = "model.codex.unanswered"
)

// CodexUnansweredAfter is how long after an ask the token may stay the
// one refused before the owner is told, as shipped (the bound, where that
// is shorter): ten of the renewal's rounds of a minute, and its own
// retries of a failed renewal within them.
const CodexUnansweredAfter = 10 * time.Minute

// CodexRefreshEvery is the bound on the meter's asks as shipped: at most
// one in half an hour.
const CodexRefreshEvery = 30 * time.Minute

// CodexRefusal is what TypeCodexRefresh and TypeCodexRefused say: the step,
// the host's status and its code where that is lowercase words, when the
// row of refusals began, when the renewal was asked; nothing of the token
// or the account.
type CodexRefusal struct {
	Step    string    `json:"step"` // asked, renewed, passed (TypeCodexRefresh); refused (TypeCodexRefused); unanswered (TypeCodexUnanswered)
	Status  int       `json:"status,omitempty"`
	Code    string    `json:"code,omitempty"`
	Path    string    `json:"path,omitempty"`
	Since   time.Time `json:"since,omitzero"`
	Asked   time.Time `json:"asked,omitzero"`
	Renewed bool      `json:"renewed,omitempty"` // passed: with a token other than the one refused at the ask
	Unasked string    `json:"unasked,omitempty"` // asked, unanswered: why the ask could not be written
	Waited  string    `json:"waited,omitempty"`  // unanswered: how long the token stayed after the ask
}

// CodexRenew asks the renewal to renew the plan's sign-in when the host
// refuses it. Shared by the meter's listeners that put that sign-in on
// (the agents' and the trials'). A nil CodexRenew asks nothing.
type CodexRenew struct {
	// AskFile is where the renewal reads the ask: written whole, its
	// content the time asked and what the host said. Nothing of the token.
	// Empty disables asks while still observing scheduled renewals.
	AskFile string
	// Every bounds the asks: at most one in so long (CodexRefreshEvery
	// where 0).
	Every time.Duration
	// Emit records a step in the dispatcher's log (its ID makes the same
	// step one event); nil: the meter's log alone.
	Emit func(typ, id string, at time.Time, r CodexRefusal)
	Log  *slog.Logger
	Now  func() time.Time
	// Token is the sign-in's token as held now, read again where the
	// renewal writes it; nil: no ask is watched for an answer.
	Token func() string
	// Unanswered is how long after an ask the token may stay the one
	// refused before the owner is told: CodexUnansweredAfter where 0, and
	// never longer than Every.
	Unanswered time.Duration
	// After runs f once d has passed; nil is time.AfterFunc.
	After func(d time.Duration, f func())

	mu       sync.Mutex
	ended    bool            // told to end (End): asks nothing, tells nothing
	since    time.Time       // a row of refusals runs since then; zero: none
	paths    map[string]bool // the paths refused in the row
	asked    time.Time       // the last ask, kept across rows for the bound
	askedSig string          // the refused token's digest at the ask
	fresh    string          // the digest of another token refused after the ask
	freshAt  time.Time       // when that one was first refused
	told     bool            // the owner was told in this row
	unheard  bool            // the owner was told in this row of an ask unanswered
}

// CodexRefusedGrace is how long after the first refusal of a renewed token
// a refusal of it tells the owner: one refusal at the moment of the swap
// (a request made just before it, the host not yet taking the new token
// everywhere) tells nothing.
const CodexRefusedGrace = 30 * time.Second

func (r *CodexRenew) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *CodexRenew) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// tokenSig is a token's digest, to tell a renewed token from the one
// refused: never the token itself, nor kept past the row.
func tokenSig(token string) string {
	s := sha256.Sum256([]byte(strings.TrimPrefix(token, "Bearer ")))
	return hex.EncodeToString(s[:8])
}

// End says the meter is told to end (ADR 0178): the renewals
// beside it have ended already, so nothing would read an ask, and a token
// refused here may be one renewed since beside the meter after it. That
// one asks, and tells the owner, from here.
func (r *CodexRenew) End() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = true
}

// Refused is a refusal of the sign-in token by the host, with its status
// and code. The first in a row, or the first after Every, asks the
// renewal. A token other than the one refused at the ask (the renewal's,
// or a person's) refused again CodexRefusedGrace after its first refusal,
// and within twice Every of the ask, is told to the owner, once in the
// row, and asks no more; one refused later than that starts a row of its
// own.
func (r *CodexRenew) Refused(token string, status int, code, path string) {
	if r == nil || r.AskFile == "" {
		return
	}
	now, sig := r.now(), tokenSig(token)
	r.mu.Lock()
	if r.ended {
		r.mu.Unlock()
		return
	}
	if r.since.IsZero() {
		r.since, r.paths = now, map[string]bool{}
	}
	r.paths[path] = true
	if r.told {
		r.mu.Unlock()
		return
	}
	askedInRow := !r.asked.IsZero() && !r.asked.Before(r.since)
	if askedInRow && sig != r.askedSig {
		if now.Sub(r.asked) > 2*r.every() {
			// Long after the ask: not the renewal's answer to it, but a
			// refusal of its own.
			r.since, r.paths, r.unheard = now, map[string]bool{path: true}, false
		} else {
			if r.fresh != sig {
				r.fresh, r.freshAt = sig, now
			}
			if now.Sub(r.freshAt) < CodexRefusedGrace {
				r.mu.Unlock()
				return
			}
			// Renewed since the ask, and refused all the same: a renewal
			// does not cure it.
			r.told = true
			rec := CodexRefusal{Step: "refused", Status: status, Code: code, Path: path, Since: r.since, Asked: r.asked}
			r.mu.Unlock()
			r.log().Error("the plan's host refuses the sign-in held since the meter asked for a renewal; the owner is told", "status", status, "code", code, "path", path, "asked", rec.Asked.UTC().Format(time.RFC3339))
			r.emit(TypeCodexRefused, "codex/refused/"+rec.Since.UTC().Format(time.RFC3339Nano), now, rec)
			return
		}
	}
	if !r.asked.IsZero() && now.Sub(r.asked) < r.every() {
		r.mu.Unlock()
		return
	}
	r.asked, r.askedSig, r.fresh = now, sig, ""
	rec := CodexRefusal{Step: "asked", Status: status, Code: code, Path: path, Since: r.since, Asked: now}
	r.mu.Unlock()
	if err := r.write(now, status, code); err != nil {
		rec.Unasked = "the ask could not be written: " + err.Error()
		r.log().Error("the plan's host refuses the sign-in, and the renewal could not be asked to renew it", "status", status, "code", code, "error", err)
	} else {
		r.log().Warn("the plan's host refuses the sign-in; the renewal is asked to renew it at once", "status", status, "code", code, "path", path)
	}
	r.emit(TypeCodexRefresh, "codex/asked/"+now.UTC().Format(time.RFC3339Nano), now, rec)
	if r.Token != nil {
		wait := r.unanswered()
		r.after(wait, func() { r.answered(rec, sig, wait) })
	}
}

// answered looks, a while after an ask, at whether the renewal answered
// it: a token other than the one refused at the ask (or none) is an
// answer, whatever came of it (a renewed token refused too is told by
// Refused; a renewal refused, by the renewal). The same token still held,
// in the same row and with no ask since, is not: the renewal did not read
// the ask, is not running, or could not renew, and nothing else tells of
// it. Told to the owner once in the row.
func (r *CodexRenew) answered(ask CodexRefusal, sig string, wait time.Duration) {
	r.mu.Lock()
	if r.ended || !r.since.Equal(ask.Since) || !r.asked.Equal(ask.Asked) || r.told || r.unheard {
		r.mu.Unlock()
		return
	}
	if token := r.Token(); token == "" || tokenSig(token) != sig {
		r.mu.Unlock()
		return
	}
	r.unheard = true
	now := r.now()
	rec := CodexRefusal{Step: "unanswered", Status: ask.Status, Code: ask.Code, Path: ask.Path, Since: ask.Since, Asked: ask.Asked,
		Unasked: ask.Unasked, Waited: wait.String()}
	r.mu.Unlock()
	r.log().Error("the renewal gave no other sign-in after the meter's ask, while the plan's host refuses the one held; the owner is told",
		"asked", ask.Asked.UTC().Format(time.RFC3339), "waited", wait.String())
	r.emit(TypeCodexUnanswered, "codex/unanswered/"+ask.Since.UTC().Format(time.RFC3339Nano), now, rec)
}

func (r *CodexRenew) unanswered() time.Duration {
	d := r.Unanswered
	if d <= 0 {
		d = CodexUnansweredAfter
	}
	return min(d, r.every())
}

func (r *CodexRenew) after(d time.Duration, f func()) {
	if r.After != nil {
		r.After(d, f)
		return
	}
	time.AfterFunc(d, f)
}

// Renewed lifts a queue hold without claiming the host has accepted the
// new sign-in. Only Passed ends a row for the meter's notices (ADR 0155).
func (r *CodexRenew) Renewed() {
	if r == nil {
		return
	}
	now := r.now()
	r.emit(TypeCodexRefresh, "codex/renewed/"+now.UTC().Format(time.RFC3339Nano), now, CodexRefusal{Step: "renewed"})
}

// WatchRenewals reads the sign-in even while the queue and split are
// sending no requests. The credential reader reports changes on any read.
func (r *CodexRenew) WatchRenewals(ctx context.Context, every time.Duration) {
	if r == nil || r.Token == nil || r.Emit == nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.Token()
		}
	}
}

// Passed is a request the host answered with the sign-in taken, on path:
// a turn, or a path refused in the row, ends a row of refusals (another
// path passing does not say the refused ones are taken). A row with an
// ask is recorded (renewed or not); none is told.
func (r *CodexRenew) Passed(token, path string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.since.IsZero() || (path != CodexTurnPath && !r.paths[path]) {
		r.mu.Unlock()
		return
	}
	now := r.now()
	rec := CodexRefusal{Step: "passed", Since: r.since}
	askedInRow := !r.asked.IsZero() && !r.asked.Before(r.since)
	if askedInRow {
		rec.Asked, rec.Renewed = r.asked, tokenSig(token) != r.askedSig
	}
	r.since, r.paths, r.told, r.unheard, r.askedSig, r.fresh = time.Time{}, nil, false, false, "", ""
	r.mu.Unlock()
	r.log().Info("the plan's host takes the sign-in again", "since", rec.Since.UTC().Format(time.RFC3339), "asked", askedInRow, "renewed", rec.Renewed)
	if askedInRow {
		r.emit(TypeCodexRefresh, "codex/passed/"+now.UTC().Format(time.RFC3339Nano), now, rec)
	}
}

func (r *CodexRenew) every() time.Duration {
	if r.Every > 0 {
		return r.Every
	}
	return CodexRefreshEvery
}

func (r *CodexRenew) emit(typ, id string, at time.Time, rec CodexRefusal) {
	if r.Emit != nil {
		r.Emit(typ, id, at, rec)
	}
}

// write puts the ask where the renewal reads it, in one step.
func (r *CodexRenew) write(at time.Time, status int, code string) error {
	said := "status " + strconv.Itoa(status)
	if code != "" {
		said += " " + code
	}
	b, _ := json.Marshal(map[string]string{"asked": at.UTC().Format(time.RFC3339Nano), "said": said})
	tmp := filepath.Join(filepath.Dir(r.AskFile), "."+filepath.Base(r.AskFile)+".new")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, r.AskFile)
}

// codexPlainCode is the shape of a code said in the records: lowercase
// words, as the host's and OAuth's are, which no token is.
var codexPlainCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// codexCredentialRefused says whether an error the plan's host answered is
// its refusal of the sign-in, and its code (held to codexPlainCode, else
// ""). A 401 always is (Codex itself renews on one, and on no other). A
// 403 is when it says so the way the host says a credential's error, in
// the identity headers Codex reads (x-openai-authorization-error, or
// x-error-json whose error.code is a token's), or by a code of a token's
// in its body; a 403 for a policy (inference_hook_denied, a workspace
// denied, a program not enabled, a model not found, Cloudflare's page, a
// 403 that says nothing) is not, and a renewal is not asked for it.
func codexCredentialRefused(status int, h http.Header, body []byte) (bool, string) {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return false, ""
	}
	// The code: the body's (error.code, detail.code), else the identity
	// header's, the first that is plain words.
	var b struct {
		Error  json.RawMessage `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	var codes []string
	if json.Unmarshal(bytes.TrimSpace(body), &b) == nil {
		codes = append(codes, codeOf(b.Error), codeOf(b.Detail))
	}
	header := ""
	if raw := strings.TrimSpace(h.Get("X-Error-Json")); raw != "" {
		if dec, err := base64.StdEncoding.DecodeString(raw); err == nil {
			var x struct {
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(dec, &x) == nil {
				header = codeOf(x.Error)
			}
		}
	}
	code := ""
	for _, c := range append(codes, header) {
		if codexPlainCode.MatchString(c) {
			code = c
			break
		}
	}
	if status == http.StatusUnauthorized {
		return true, code
	}
	if codexPolicyCodes[code] {
		return false, code
	}
	return strings.TrimSpace(h.Get("X-Openai-Authorization-Error")) != "" || codexTokenCode(code) || codexTokenCode(header), code
}

// codeOf is an error's code: {"code": ...} or a string alone.
func codeOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.Code
	}
	return ""
}

// codexTokenCode is a code that is a token's (token_expired,
// token_invalidated, token_revoked, token_invalid, invalid_token).
func codexTokenCode(code string) bool {
	return strings.HasPrefix(code, "token_") || code == "invalid_token"
}

// codexPolicyCodes are the host's 403s for a policy, as Codex reads them
// (codex-api's api_bridge.rs and error.rs): a renewal changes none of them.
var codexPolicyCodes = map[string]bool{
	CodexRefusalCode: true, "request_authorization_denied": true, "codex_workspace_access_denied": true,
	"invalid_workspace_selected": true, "access_program_not_enabled": true, "misalignment_policy_violation": true,
	"model_not_found": true, "usage_limit_reached": true,
}
