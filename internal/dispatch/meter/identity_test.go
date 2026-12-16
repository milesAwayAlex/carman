package meter

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestR7MeterAnswersWhoTheAccountIs (ADR new-harness-env): the harness's
// calls for who the account is (its profile, its bootstrap, its roles) are
// answered by the meter with the API's refusal of a token without the
// profile's scope, the same whatever credential the meter holds, and none
// reaches the API, which here would answer them with an account; they are
// counted as the harness's other requests refused. Its other calls under
// /api/ still go to the API.
func TestR7MeterAnswersWhoTheAccountIs(t *testing.T) {
	var mu sync.Mutex
	reached := map[string]int{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// What a credential with the profile's scope would be told.
		io.WriteString(w, `{"account":{"uuid":"a-1","email":"one@example.com"},"organization":{"uuid":"o-1"}}`)
	}))
	t.Cleanup(api.Close)
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	one := meterFor(t, api, ledger, func() (string, error) { return "Bearer account-one", nil })
	two := meterFor(t, api, ledger, func() (string, error) { return "Bearer account-two", nil })

	calls := map[string]string{
		"/api/oauth/profile": "any_of(user:profile, user:office)",
		"/api/claude_cli/bootstrap?entrypoint=sdk-cli&model=claude": "any_of(user:ccr_inference, user:profile)",
		"/api/oauth/claude_cli/roles":                               "user:profile",
		"/API/OAuth/Profile/":                                       "any_of(user:profile, user:office)",
	}
	asked := 0
	for path, scope := range calls {
		var bodies []string
		for _, front := range []*httptest.Server{one, two} {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				req, _ := http.NewRequest(method, front.URL+path, nil)
				req.Header.Set("X-Egress-Caller", "10.0.0.1")
				req.Header.Set("Authorization", "Bearer sk-ant-oat01-held-by-the-egress-proxy")
				resp, err := http.DefaultTransport.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				asked++
				if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Content-Type") != "application/json" {
					t.Errorf("%s %s: %d %q", method, path, resp.StatusCode, resp.Header.Get("Content-Type"))
				}
				var e struct {
					Type  string
					Error struct {
						Type, Message string
						Details       struct {
							ErrorCode string `json:"error_code"`
						}
					}
				}
				if err := json.Unmarshal(body, &e); err != nil || e.Type != "error" || e.Error.Type != "permission_error" ||
					e.Error.Details.ErrorCode != "oauth_scope_insufficient" || e.Error.Message != "OAuth token does not meet scope requirement "+scope {
					t.Errorf("%s %s: not the API's refusal of a setup-token: %s", method, path, body)
				}
				bodies = append(bodies, string(body))
			}
		}
		for _, b := range bodies[1:] {
			if b != bodies[0] {
				t.Errorf("%s: answered differently by credential or method: %q and %q", path, bodies[0], b)
			}
		}
	}
	// The harness's other calls go on as before.
	for _, path := range []string{"/api/oauth/usage", "/api/claude_code/settings", "/api/oauth/profiles"} {
		req, _ := http.NewRequest(http.MethodGet, one.URL+path, nil)
		req.Header.Set("X-Egress-Caller", "10.0.0.1")
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d, not passed on", path, resp.StatusCode)
		}
	}
	// An address that is no agent's is refused before anything is answered.
	req, _ := http.NewRequest(http.MethodGet, one.URL+"/api/oauth/profile", nil)
	req.Header.Set("X-Egress-Caller", "10.0.0.9")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Errorf("no agent's pod asking who the account is: %d", resp.StatusCode)
	}
	mu.Lock()
	for path, n := range reached {
		if strings.Contains(strings.ToLower(path), "profile") && path != "/api/oauth/profiles" || strings.Contains(path, "bootstrap") || strings.Contains(path, "roles") {
			t.Errorf("%s reached the API %d times", path, n)
		}
	}
	if reached["/api/oauth/usage"] != 1 || reached["/api/oauth/profiles"] != 1 {
		t.Errorf("the other calls did not reach the API: %v", reached)
	}
	mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	var side, sideErrors, requests int64
	for _, r := range ledger.Due(true) {
		if r.Agent == "dreamer" && r.Model == "" {
			side += r.Side
			sideErrors += r.SideErrors
			requests += r.Requests
		}
	}
	if requests != int64(asked)+3 || side != int64(asked)+3 || sideErrors != int64(asked) {
		t.Errorf("counted: %d requests, %d side, %d side errors; want %d, %d, %d", requests, side, sideErrors, asked+3, asked+3, asked)
	}
}
