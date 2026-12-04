package meter

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// Withholding the standing (ADR 0088).
//
// This is the one place where the meter changes what a caller sees of an
// answer. It is done only where the bindings decide, only for an answer
// (2xx) whose standing says rejected (the account is past a limit and
// answered all the same, on extra usage), and only to a session that
// leaves that account for it: one the bindings have just moved off it,
// and one they keep there a little longer until its harness has
// compacted. A session that stays on such an account is shown what the
// API said.
//
// Why. What a harness hears of one account it goes on believing on the
// next. Told by the account it leaves that its model runs on usage
// credits, and then by the account it moves to that credits are off, it
// switched a session to another model for the rest of its life
// (2026-12-04, "requires usage credits"; only a restart undid it). And
// from the first answer that says rejected it asks for the five-minute
// cache for its main conversation; one answer that says allowed puts it
// back on the hour: a session kept on the account to be compacted would
// find its prompt in no cache five minutes on, and the compaction would
// pay for all of it as input. A session that is leaving the account is
// not told the account's trouble.
//
// What is changed, and nothing else:
//
//	anthropic-ratelimit-unified-status               rejected -> allowed
//	anthropic-ratelimit-unified-WINDOW-status        rejected -> allowed (each window that says rejected)
//	anthropic-ratelimit-unified-WINDOW-utilization   of such a window, 1 or more -> 0.99
//	anthropic-ratelimit-unified-representative-claim -> a window that did not say rejected (the fullest), or taken off
//	anthropic-ratelimit-unified-reset                -> that window's reset, or taken off
//
// The other windows' utilization, the overage headers and every other
// header are as the API sent them. The meter reads the true standing
// before this (its readings, the accounts and the bindings are told what
// the API said), and counts each answer it passed on so.

// saysRejected says an answer's own standing is rejected.
func saysRejected(h http.Header) bool {
	return strings.EqualFold(strings.TrimSpace(h.Get(unified+"status")), "rejected")
}

// withhold makes the standing an answer's headers carry say allowed.
func withhold(h http.Header) {
	type window struct {
		short       string
		utilization string
		reset       string
	}
	var open []window // the windows that did not say rejected
	for name := range h {
		short, ok := strings.CutPrefix(strings.ToLower(name), unified)
		if !ok {
			continue
		}
		short, ok = strings.CutSuffix(short, "-status")
		if !ok || short == "" {
			continue // the answer's own status, and what is no window's
		}
		if _, isWindow := windowName(short); !isWindow {
			continue // overage-status and the like: left as they are
		}
		if strings.EqualFold(strings.TrimSpace(h.Get(name)), "rejected") {
			h.Set(name, "allowed")
			// Not past it, to whoever reads the number.
			if u, err := strconv.ParseFloat(strings.TrimSpace(h.Get(unified+short+"-utilization")), 64); err == nil && u >= 1 {
				h.Set(unified+short+"-utilization", "0.99")
			}
			continue
		}
		open = append(open, window{short: short, utilization: h.Get(unified + short + "-utilization"), reset: h.Get(unified + short + "-reset")})
	}
	h.Set(unified+"status", "allowed")
	// The limit the answer names as the one that decided: one that is not
	// rejected, the fullest (by name where they are as full).
	sort.Slice(open, func(i, j int) bool {
		if open[i].utilization != open[j].utilization {
			a, _ := strconv.ParseFloat(open[i].utilization, 64)
			b, _ := strconv.ParseFloat(open[j].utilization, 64)
			return a > b
		}
		return open[i].short < open[j].short
	})
	if len(open) == 0 {
		h.Del(unified + "representative-claim")
		h.Del(unified + "reset")
		return
	}
	claim, _ := windowName(open[0].short)
	h.Set(unified+"representative-claim", claim)
	if open[0].reset != "" {
		h.Set(unified+"reset", open[0].reset)
	} else {
		h.Del(unified + "reset")
	}
}
