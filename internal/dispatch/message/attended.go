package message

import "fmt"

// attendedRule is why a message to an attended agent by name is refused
// (ADR 0118), or "": its top-level tasks are the owner's conversations, and
// a message by name would start one headless, acting as him. Only the owner
// and his machine write to it by name (an ordinary task); everyone else
// writes to one of its sessions.
func (s *Service) attendedRule(c Caller, to string) string {
	kind, agent := Split(to)
	if c.Owner || c.Host || kind != "agent" || s.Attended == nil || !s.Attended(agent) {
		return ""
	}
	return fmt.Sprintf("agent %s's sessions are the owner's conversations; write to one of them (%s/NAME, as `dispatcher peers` lists them), not to the agent by name", agent, agent)
}
