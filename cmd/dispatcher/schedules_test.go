package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/memory"
)

func TestR2SchedulesFromValues(t *testing.T) {
	ss, err := parseSchedules(`[{"name":"usage","class":"agent-usage","cron":"7 * * * *","startWithin":"30m","timeout":"15m","priority":50},
		{"name":"weekly","class":"agent-x","cron":"0 15 * * 1","timeZone":"Europe/London"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 || ss[0].Template.AttemptTimeout != 15*time.Minute || ss[0].StartWithin != 30*time.Minute ||
		ss[0].Template.Priority != 50 || ss[1].TimeZone != "Europe/London" || ss[1].Template.AttemptTimeout != time.Hour {
		t.Errorf("read %+v", ss)
	}
	for _, bad := range []string{`[{"name":"a","class":"c"}]`, `[{"name":"a","class":"c","cron":"bad"}]`,
		`[{"name":"a","class":"c","cron":"* * * * *"},{"name":"a","class":"c","cron":"* * * * *"}]`, `{`} {
		if _, err := parseSchedules(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// The service declares what is listed, removes what is not, and does not
// schedule a class its check refuses.
func TestR2DeclareSchedulesReplacesTheList(t *testing.T) {
	ctx := context.Background()
	d := memory.New(dispatch.Config{Starter: nopStarter{}, MaxRunning: 1})
	defer d.Kill()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tmpl := dispatch.TaskSpec{Class: "c", AttemptTimeout: time.Minute}
	old := dispatch.Schedule{Name: "old", Cron: "0 0 * * *", Template: tmpl}
	if err := d.Declare(ctx, old); err != nil {
		t.Fatal(err)
	}
	want := []dispatch.Schedule{{Name: "a", Cron: "0 1 * * *", Template: tmpl}, {Name: "b", Cron: "0 2 * * *", Template: dispatch.TaskSpec{Class: "unsuspended", AttemptTimeout: time.Minute}}}
	check := func(_ context.Context, class string) error {
		if class == "unsuspended" {
			return errors.New("not suspended")
		}
		return nil
	}
	if err := declareSchedules(ctx, d, want, check, log); err == nil {
		t.Error("a refused class was not reported")
	}
	have, _ := d.Schedules(ctx)
	if len(have) != 1 || have[0].Name != "a" {
		t.Errorf("declared %+v, want only a", have)
	}
}

type nopStarter struct{}

func (nopStarter) Start(context.Context, dispatch.Attempt) error { return nil }

// A schedule after another waits, by default, as long as the other may run.
func TestR2ScheduleAfterFromValues(t *testing.T) {
	ss, err := parseSchedules(`[{"name":"dreamer","class":"dreamer-job","cron":"17 10 * * *","timeout":"40m"},
		{"name":"backup","class":"backup","cron":"47 10 * * *","after":"dreamer"},
		{"name":"other","class":"other","cron":"0 1 * * *","after":"nothing","afterWithin":"5m"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if ss[1].Template.After != "dreamer-job" || ss[2].Template.After != "nothing" || ss[1].Template.AfterWithin != 40*time.Minute ||
		ss[2].Template.AfterWithin != 5*time.Minute || ss[0].Template.After != "" {
		t.Errorf("read %+v", ss)
	}
	if _, err := parseSchedules(`[{"name":"a","class":"c","cron":"* * * * *","afterWithin":"5m"}]`); err == nil {
		t.Error("afterWithin without after was accepted")
	}
}

type countStarter struct{ n int }

func (c *countStarter) Start(context.Context, dispatch.Attempt) error { c.n++; return nil }

// R2: a schedule of an agent under the session lifecycle carries its
// routines, agent and budget to its tick's task, whose start is the
// runner's while the agent is run under the lifecycle, and a Job of its
// CronJob otherwise.
func TestR2ALifecycleScheduleCarriesItsRoutines(t *testing.T) {
	ss, err := parseSchedules(`[{"name":"dreamer","class":"dreamer","cron":"17 10 * * *","lifecycle":"dreamer","routines":["consolidate","distill"],"budget":4000000},
		{"name":"usage","class":"agent-usage","cron":"7 * * * *"}]`)
	if err != nil {
		t.Fatal(err)
	}
	p, err := kube.ParsePayload(ss[0].Template.Payload)
	if err != nil || p.Env[runner.EnvRoutines] != "consolidate,distill" || p.Env[runner.EnvRoutineAgent] != "dreamer" || p.Env[runner.EnvRoutineBudget] != "4000000" {
		t.Errorf("the tick's payload: %s (%v)", ss[0].Template.Payload, err)
	}
	if len(ss[1].Template.Payload) != 0 {
		t.Errorf("a schedule of no lifecycle agent carries %s", ss[1].Template.Payload)
	}
	if _, err := parseSchedules(`[{"name":"d","class":"dreamer","cron":"17 10 * * *","lifecycle":"dreamer"}]`); err == nil {
		t.Error("a lifecycle schedule with no routines was taken")
	}

	next := &countStarter{}
	tick := dispatch.Attempt{Task: ss[0].Template, Number: 1, Name: "dreamer@x#1"}
	tick.Task.ID = "dreamer@x"
	if err := (routineStarter{next: next}).Start(context.Background(), tick); err != nil || next.n != 1 {
		t.Errorf("with no lifecycle here, the tick was not a Job's: %v, %d", err, next.n)
	}
	other, _ := sessionRunningOf(func(k string) string {
		return map[string]string{"DISPATCHER_LIFECYCLE_AGENTS": "worker"}[k]
	})
	if err := (routineStarter{next: next, sessions: other}).Start(context.Background(), tick); err != nil || next.n != 2 {
		t.Errorf("for an agent not under the lifecycle, the tick was not a Job's: %v, %d", err, next.n)
	}
	mine, _ := sessionRunningOf(func(k string) string {
		return map[string]string{"DISPATCHER_LIFECYCLE_AGENTS": "worker,dreamer"}[k]
	})
	if err := (routineStarter{next: next, sessions: mine}).Start(context.Background(), tick); err == nil || next.n != 2 {
		t.Errorf("before the runner is there, the tick was started (%v, %d); want it not started yet", err, next.n)
	}
	usage := dispatch.Attempt{Task: ss[1].Template, Number: 1, Name: "usage@x#1"}
	if err := (routineStarter{next: next, sessions: mine}).Start(context.Background(), usage); err != nil || next.n != 3 {
		t.Errorf("another task was not started as a Job: %v, %d", err, next.n)
	}
}
