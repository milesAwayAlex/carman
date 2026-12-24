package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

// standingSelection carries the launch into the SessionStart hook, where
// the harness has finally named a new conversation.
func standingSelection(kind, name, id, source string) modeltier.Start {
	var a modeltier.Start
	// A later /resume in this window belongs to a different launch.
	expected := os.Getenv("AGENT_SELECTION_ID")
	if expected != "" && id != expected || expected == "" && source == "resume" {
		return a
	}
	if kind == "interactive" && name != "" && name == os.Getenv("DISPATCHER_SESSION_NAME") {
		_ = json.Unmarshal([]byte(os.Getenv("AGENT_SESSION_SELECTION")), &a)
	}
	return a
}

// A standing pod can live through many deploys. Ask even when the word
// looks like a model here. It may be a new tier or just a legacy
// ModelAtStart passed by --start-one.
func standingStart(word, name, id, dir string, getenv func(string) string) (sessionAt, modeltier.Start, error) {
	var at sessionAt
	var empty modeltier.Start
	home := codexHome(getenv)
	c, err := client()
	if err != nil {
		return at, empty, err
	}
	// A name can live on both harnesses. Only an explicit choice
	// without an id may start a different conversation.
	source := getenv("AGENT_SELECTION_SOURCE")
	byName := id == ""
	explicit := source == "select" || source == "reset"
	if source == "reset" {
		word = cmp.Or(getenv("AGENT_TIER"), getenv("AGENT_SESSION_MODEL"))
	}
	var cx, claude string
	if byName {
		var file string
		cx, file = harness.CodexSessionOf(getenv("HOME"), home, name, dir)
		claude = getenv("AGENT_CLAUDE_RESUME")
		id = cmp.Or(cx, claude)
		if cx != "" && claude != "" {
			cf, cerr := os.Stat(harness.ClaudeFile(projectsDir(), claude))
			xf, xerr := os.Stat(file)
			if cerr == nil && xerr == nil && cf.ModTime().After(xf.ModTime()) {
				id = claude
			}
		}
	}
	settings, err := readStandingSettings(c, id)
	if err != nil {
		return at, empty, err
	}
	prev := settings.Previous
	// A later --model (including default) may have only updated
	// the list because the window was already open.
	changed := prev.Harness != "" && (source == "remembered" && !matchesSelection(prev, word) || source == "entry" && !prev.FromEntry)
	if changed && source == "entry" {
		word = cmp.Or(getenv("AGENT_TIER"), getenv("AGENT_SESSION_MODEL"))
	}
	if byName && (explicit || changed) {
		id = claude
		if settings.Tiers.Harness(word) == harness.Codex {
			id = cx
		}
		settings.Previous, settings.Model = modeltier.Start{}, ""
		if changed {
			source = "select"
			if getenv("AGENT_SELECTION_SOURCE") == "entry" {
				source = "reset"
			}
		}
	} else if !byName && changed && settings.Tiers.Harness(word) != harness.Kind(prev.Harness) {
		// The pod is resuming a particular id. Leave a different
		// harness's request in the list for the next open by name.
		word = cmp.Or(prev.Tier, prev.Model)
		source = "recovered"
	}
	var conv harness.Conversation
	if id != "" {
		var found bool
		conv, found = harness.Find(home, projectsDir(), id)
		if !found {
			return at, empty, fmt.Errorf("cannot establish the harness of conversation %s in this home", id)
		}
		at.ID, at.File = id, conv.File
	}
	a, err := resolveStanding(settings, word, source, conv, getenv)
	if err != nil {
		return at, empty, err
	}
	at.Kind, at.Model, at.Effort = harness.Kind(a.Harness), a.Model, a.Effort
	return at, a, nil
}

// Allow a dispatcher restart without opening on a stale assignment.
func readStandingSettings(c *api.Client, id string) (message.Settings, error) {
	for attempt := 0; ; attempt++ {
		var settings message.Settings
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := c.Do(ctx, http.MethodGet, "/v1/attend/settings", url.Values{"session": {id}}, nil, &settings)
		cancel()
		if err == nil {
			return settings, nil
		}
		var refusal *api.Refused
		if attempt == 2 || errors.As(err, &refusal) && refusal.Status < 500 {
			return message.Settings{}, fmt.Errorf("cannot read current session settings from dispatcher: %w", err)
		}
		time.Sleep(time.Second << attempt)
	}
}

func matchesSelection(a modeltier.Start, word string) bool {
	return !a.FromEntry && word == cmp.Or(a.Tier, a.Model)
}

func resolveStanding(settings message.Settings, word, source string, conv harness.Conversation, getenv func(string) string) (modeltier.Start, error) {
	local, err := modeltier.Parse(getenv("AGENT_TIERS"))
	if err != nil {
		return modeltier.Start{}, err
	}
	tiers := settings.Tiers
	entry := getenv("AGENT_TIER")
	a := settings.Previous
	previous := a.Harness != ""
	explicit := source == "select" || source == "reset"
	fromEntry := source == "entry" || source == "reset"
	switch {
	case explicit:
		previous = false
	case source == "remembered":
		// The durable list can change while its window is still open.
		// Respect a later --model even if the first launch failed.
		previous = previous && matchesSelection(a, word)
		explicit = !previous && a.Harness != ""
	case fromEntry:
		// A model supplied by --start-one is only the last launch.
		// An empty model column in the list identifies an entry default.
		previous = previous && a.FromEntry && a.Follows()
	}
	if fromEntry {
		word = cmp.Or(entry, getenv("AGENT_SESSION_MODEL"))
	}
	if !previous {
		model, effort, tier := tiers.Resolve(word)
		old, known := local[word]
		if known || word == entry {
			tier = word
		}
		if source == "recovered" && conv.ID != "" && (settings.Model != "" || conv.Model != "") {
			// Without a list entry an older concrete model may be a pin.
			model, effort, tier = cmp.Or(settings.Model, conv.Model, word), "", ""
		}
		a = modeltier.Start{Tier: tier, FromEntry: fromEntry, Model: model, Effort: effort, Harness: string(tiers.Harness(tier))}
		if conv.ID != "" {
			if tier != "" && explicit && tiers[tier].Model != "" && tiers.Harness(tier) != conv.Harness {
				return a, fmt.Errorf("tier %s cannot move a %s conversation to %s", tier, conv.Harness, tiers.Harness(tier))
			}
			a.Harness = string(conv.Harness)
		}
		if tier == "" {
			if conv.Harness != harness.Codex || local.Harness(entry) == harness.Codex {
				a.Effort = getenv("AGENT_EFFORT")
			}
		} else if conv.ID != "" && !explicit {
			a.Model = cmp.Or(settings.Model, conv.Model)
			a.Effort = ""
			if known && local.Harness(word) == conv.Harness && modeltier.SameModel(old.Model, a.Model) {
				a.Effort = old.Effort
			}
			if a.Model == "" {
				a.Model, a.Effort = tiers[tier].Model, tiers[tier].Effort
				if tiers.Harness(tier) != conv.Harness {
					a.Model = ""
				}
			}
		} else if tiers[tier].Model == "" {
			return a, fmt.Errorf("tier %s is unavailable", tier)
		}
	}
	if a.Follows() && a.Tier == entry {
		a.Follow.Override = getenv("AGENT_SESSION_EFFORT_OVERRIDE")
		a.Follow.Default = getenv("AGENT_SESSION_EFFORT_DEFAULT")
		if !previous && (conv.ID == "" || explicit) {
			a.Effort = cmp.Or(a.Follow.Override, a.Effort, a.Follow.Default)
		}
	}
	if conv.ID != "" && a.Harness != string(conv.Harness) {
		return a, fmt.Errorf("conversation %s belongs to %s, recorded harness is %s", conv.ID, conv.Harness, a.Harness)
	}
	a, _ = tiers.Refresh(a)
	if a.Follow.Missing && a.Model == "" {
		return a, fmt.Errorf("no last model for missing pair %s/%s", a.Tier, a.Harness)
	}
	if a.Harness == string(harness.Codex) {
		release := a.Tier
		if release == "" && local.Harness(entry) == harness.Codex {
			release = entry
		}
		if _, err := harness.StandingMode(harness.Codex, release, harness.PodFromEnv(getenv)); err != nil {
			return a, err
		}
		if !harness.Codex.TakesEffort(a.Effort) {
			a.Effort = ""
		}
	}
	if !a.ValidSelection() {
		return a, fmt.Errorf("invalid session settings")
	}
	return a, nil
}
