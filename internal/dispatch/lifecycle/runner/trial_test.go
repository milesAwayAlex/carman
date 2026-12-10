package runner

import (
	"context"
	"testing"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// A trial's dispatcher lists only what carries its label
// (DISPATCHER_SELECTOR=trial=NAME), and the trial's down deletes only
// that (ADR 0054). Every object the runner makes there carries it: a
// session's volume, a volume made again, a scratch volume, the session's
// Job and pod, and a job on a volume; and the runner lists its volumes
// again. Without it a trial's session volumes outlived the trial.
func TestR6_ATrialsSessionObjectsCarryItsLabel(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.runner.Kube.Selector = "trial=t1"
	for _, name := range []string{"agent-builder", "session-tier"} {
		cj := cronJob(name)
		cj["metadata"].(map[string]any)["labels"].(map[string]any)["trial"] = "t1"
		h.api.cronjobs[name] = cj
	}
	task := h.task("a change")
	sid := task.Sessions[0]
	if _, err := h.runner.NewVolume(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if err := h.runner.NewScratch(ctx, sid, "session-"+sid+"-scratch-1"); err != nil {
		t.Fatal(err)
	}
	if len(h.api.claims) != 3 {
		t.Fatalf("claims: %v; want the session's first, a second and a scratch", h.api.claims)
	}
	for name, c := range h.api.claims {
		if l := kube.Dig(c, "metadata", "labels", "trial"); l != "t1" {
			t.Errorf("claim %s is labelled trial=%v; want t1", name, l)
		}
	}
	objs, err := h.runner.Objects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(objs); n != 3 {
		t.Errorf("the runner lists %d of its 3 volumes again: %+v", n, objs)
	}

	a := dispatch.Attempt{Task: h.submitted[0], Number: 1, Name: dispatch.AttemptName(h.submitted[0].ID, 1)}
	if err := h.starter.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	job := h.api.jobs[kube.JobName(a.Task.ID, 1)]
	if kube.Dig(job, "metadata", "labels", "trial") != "t1" || kube.Dig(job, "spec", "template", "metadata", "labels", "trial") != "t1" {
		t.Errorf("the session's Job is labelled %v, its pod %v; want trial=t1 on both",
			kube.Dig(job, "metadata", "labels"), kube.Dig(job, "spec", "template", "metadata", "labels"))
	}
	if err := h.runner.RunOnVolume(ctx, VolumeJob{Name: "copy-1", Session: sid, Volume: "session-" + sid, Command: []string{"session-tier", "copy"}}); err != nil {
		t.Fatal(err)
	}
	vj := h.api.jobs["copy-1"]
	if kube.Dig(vj, "metadata", "labels", "trial") != "t1" || kube.Dig(vj, "spec", "template", "metadata", "labels", "trial") != "t1" {
		t.Errorf("the job on the volume is labelled %v; want trial=t1", kube.Dig(vj, "metadata", "labels"))
	}

	// An installation's dispatcher has no selector, and adds no label.
	h.runner.Kube.Selector = ""
	if err := h.runner.NewScratch(ctx, sid, "session-"+sid+"-scratch-2"); err != nil {
		t.Fatal(err)
	}
	if l, ok := kube.Dig(h.api.claims["session-"+sid+"-scratch-2"], "metadata", "labels").(map[string]any); !ok || l["trial"] != nil || len(l) != 2 {
		t.Errorf("an installation's volume is labelled %v; want the session's and lifecycle's only", l)
	}
}
