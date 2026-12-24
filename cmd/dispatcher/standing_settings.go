package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

// standingSelection carries the launch into the SessionStart hook, where
// the harness has finally named a new conversation.
func standingSelection(kind, name string) modeltier.Start {
	var a modeltier.Start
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
	if id == "" {
		id, _ = harness.CodexSessionOf(getenv("HOME"), home, name, dir)
		if id != "" && getenv("AGENT_CLAUDE_RESUME") != "" {
			return at, empty, fmt.Errorf("both harnesses have a conversation named %s, specify its id", name)
		}
		if id == "" {
			id = getenv("AGENT_CLAUDE_RESUME")
		}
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
	c, err := client()
	if err != nil {
		return at, empty, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var settings message.Settings
	if err = c.Do(ctx, http.MethodGet, "/v1/attend/settings", url.Values{"session": {id}}, nil, &settings); err != nil {
		return at, empty, fmt.Errorf("cannot read current session settings from dispatcher: %w", err)
	}
	a, err := standingChoice(settings, word, conv, getenv)
	if err != nil {
		return at, empty, err
	}
	at.Kind, at.Model, at.Effort = harness.Kind(a.Harness), a.Model, a.Effort
	return at, a, nil
}

func standingChoice(settings message.Settings, word string, conv harness.Conversation, getenv func(string) string) (modeltier.Start, error) {
	local, err := modeltier.Parse(getenv("AGENT_TIERS"))
	if err != nil {
		return modeltier.Start{}, err
	}
	tiers := settings.Tiers
	entry := getenv("AGENT_TIER")
	source := getenv("AGENT_SELECTION_SOURCE")
	a := settings.Previous
	previous := a.Harness != "" && source != "select"
	if !previous {
		// Only an actual remembered tier is evidence on an old conversation.
		// A concrete model that matches the entry's old default may be a pin.
		model, effort, tier := tiers.Resolve(word)
		old, known := local[word]
		if tier == "" && known {
			tier = word
		}
		if tier == "" && entry != "" && word == entry {
			tier = entry
		}
		legacyPin := source == "entry" || (source == "remembered" && word == settings.Model)
		if conv.ID != "" && legacyPin {
			model, effort, tier = cmp.Or(settings.Model, conv.Model), "", ""
			if model == "" {
				return a, fmt.Errorf("no recorded model for %s, open with --model", conv.ID)
			}
		}
		a = modeltier.Start{Tier: tier, Model: model, Effort: effort, Harness: string(tiers.Harness(tier))}
		if conv.ID != "" {
			if tier != "" && source == "select" && tiers[tier].Model != "" && tiers.Harness(tier) != conv.Harness {
				return a, fmt.Errorf("tier %s cannot move a %s conversation to %s", tier, conv.Harness, tiers.Harness(tier))
			}
			a.Harness = string(conv.Harness)
		}
		if tier == "" {
			if conv.Harness != harness.Codex || local.Harness(entry) == harness.Codex {
				a.Effort = getenv("AGENT_EFFORT")
			}
		} else {
			if tier == entry {
				a.Follow.Override = getenv("AGENT_SESSION_EFFORT_OVERRIDE")
				a.Follow.Default = getenv("AGENT_SESSION_EFFORT_DEFAULT")
			}
			if conv.ID != "" && source != "select" {
				a.Model = cmp.Or(settings.Model, conv.Model)
				a.Effort = ""
				if known && local.Harness(word) == conv.Harness && modeltier.SameModel(old.Model, a.Model) {
					a.Effort = old.Effort
				}
			} else {
				if tiers[tier].Model == "" {
					return a, fmt.Errorf("tier %s is unavailable", tier)
				}
				a.Effort = cmp.Or(a.Follow.Override, a.Effort, a.Follow.Default)
			}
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
