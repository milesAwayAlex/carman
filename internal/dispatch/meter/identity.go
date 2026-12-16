package meter

import (
	"encoding/json"
	"net/http"
	"strings"
)

// The harness's calls that say who the account is: its profile (the
// account and its organization), the bootstrap it asks at each start
// (which carries the same with a wider scope), and the account's roles in
// its organization. The meter answers them itself, the same whatever
// account or credential it holds, and sends none of them on (ADR
// new-harness-env): the harness's sessions move between the installation's
// accounts at the meter (ADR 0088), and by its release notes a harness that
// can tell one account from another stops a session that moved (Claude
// Code 2.1.339, and `claude -p` from 2.1.341); that stop was not seen on
// 2.1.348 here. Today the API itself refuses these calls to a setup-token
// (inference scope only), so this changes nothing the harness sees: it is
// a precaution, making that refusal the meter's, so that a credential of
// wider scope changes nothing either.
//
// The answer is the API's own refusal of a setup-token, as it was on
// 2026-12-16 (status, type, code and words; no request id): the harness
// reads it as a token without the profile's scope and goes on without
// the account, as it always has here.
var accountCalls = map[string][]string{
	"/api/oauth/profile":          {"user:profile", "user:office"},
	"/api/claude_cli/bootstrap":   {"user:ccr_inference", "user:profile"},
	"/api/oauth/claude_cli/roles": {"user:profile"},
}

// accountCall says whether a request is one of the calls the meter
// answers itself, and the scopes its answer names.
func accountCall(r *http.Request) ([]string, bool) {
	scopes, ok := accountCalls[strings.ToLower(plainPath(r))]
	return scopes, ok
}

// answerAccount answers a call for who the account is as the API answers
// it for a token without the profile's scope.
func answerAccount(w http.ResponseWriter, scopes []string) {
	words := "OAuth token does not meet scope requirement " + scopes[0]
	if len(scopes) > 1 {
		words = "OAuth token does not meet scope requirement any_of(" + strings.Join(scopes, ", ") + ")"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Should-Retry", "false")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    "permission_error",
			"message": words,
			"details": map[string]any{
				"error_code":       "oauth_scope_insufficient",
				"error_visibility": "user_facing",
				"match":            "any",
				"required_scopes":  scopes,
			},
		},
	})
}
