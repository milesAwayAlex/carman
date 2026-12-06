package message

import "testing"

// R6 (ADR new-session-attach): a pod of a Job with a long name is known as
// the Job's though Kubernetes cut the name for the pod, as it does for the
// lifecycle's Jobs; a pod of another Job is not.
func TestR6JobOfAPodWhoseNameWasCut(t *testing.T) {
	s := &Service{JobName: func(task string, n int) string {
		return map[string]string{
			"lifecycle-attach/c215": "lifecycle-attach-c215a881-7d9d-4fce-810e-cf6e99de5a-xa68517e1-1",
			"short":                 "short-1",
		}[task]
	}}
	for _, c := range []struct {
		pod, task, attempt string
		want               bool
	}{
		{"lifecycle-attach-c215a881-7d9d-4fce-810e-cf6e99de5a-xa6851rsjvn", "lifecycle-attach/c215", "lifecycle-attach/c215#1", true},
		{"lifecycle-attach-c215a881-7d9d-4fce-810e-cf6e99de5a-xa6852rsjvn", "lifecycle-attach/c215", "lifecycle-attach/c215#1", false},
		{"short-1-abcde", "short", "short#1", true},
		{"short-10-abcde", "short", "short#1", false},
	} {
		if got := s.jobOf(c.pod, c.task, c.attempt); got != c.want {
			t.Errorf("jobOf(%s, %s): %v, want %v", c.pod, c.task, got, c.want)
		}
	}
}
