package podusage

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The steps rows are kept at, in seconds, and how long each is kept.
const (
	StepMinute = 60
	StepFive   = 300
	StepHour   = 3600
)

// Keep is how long the rows of a step are kept: minutes a day, five
// minutes eight days, hours 92 days; the starts as long as hours.
var Keep = map[int]time.Duration{
	StepMinute: 25 * time.Hour,
	StepFive:   8 * 24 * time.Hour,
	StepHour:   92 * 24 * time.Hour,
}

// RollBack is how far back the first roll after a start makes rows
// again, so that what a stopped dispatcher did not roll is made up: a
// day, the minutes kept less an hour.
const RollBack = 24 * time.Hour

// StepFor is the finest step whose rows still cover a window that begins
// at since.
func StepFor(since, now time.Time) int {
	switch age := now.Sub(since); {
	case age <= 24*time.Hour:
		return StepMinute
	case age <= 8*24*time.Hour:
		return StepFive
	}
	return StepHour
}

// By is what pod rows may be grouped by.
var By = []string{"kind", "agent", "namespace", "task", "session", "trial", "object", "pod"}

// ParseBy reads a grouping (kind,agent).
func ParseBy(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return []string{"kind", "agent"}, nil
	}
	var out []string
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if !slices.Contains(By, f) {
			return nil, fmt.Errorf("cannot group by %q: one or more of %s", f, strings.Join(By, ", "))
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out, nil
}

// PodRow is a group of pods' use over a window: the percentiles are of
// the samples (a pod's reading in a minute, or its mean over five minutes
// or an hour at those steps); the maxima are of every reading.
type PodRow struct {
	Group map[string]string `json:"group"`
	// Unknown is why the owner could not be said, where it could not.
	Unknown string  `json:"unknown,omitempty"`
	Pods    int     `json:"pods"`
	Samples int     `json:"samples"`
	MemP50  float64 `json:"mem_p50"` // bytes
	MemP95  float64 `json:"mem_p95"`
	MemMax  float64 `json:"mem_max"`
	CPUP50  float64 `json:"cpu_p50"` // cores
	CPUP95  float64 `json:"cpu_p95"`
	CPUMax  float64 `json:"cpu_max"`
}

// PodsReport is the pods' use over a window.
type PodsReport struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	Step  int       `json:"step"`
	By    []string  `json:"by"`
	Rows  []PodRow  `json:"rows"`
}

// HourRow is a node's hour: means over its samples, and the worst.
type HourRow struct {
	Node           string    `json:"node"`
	Hour           time.Time `json:"hour"`
	Samples        int       `json:"samples"`
	CPU            float64   `json:"cpu"`
	CPUMax         float64   `json:"cpu_max"`
	CPUCapacity    float64   `json:"cpu_capacity"`
	Memory         float64   `json:"memory"`
	MemoryMax      float64   `json:"memory_max"`
	MemoryCapacity float64   `json:"memory_capacity"`
	MemoryAvailMin float64   `json:"memory_available_min"`
	CPUSome        float64   `json:"cpu_some"`
	CPUSomeMax     float64   `json:"cpu_some_max"`
	MemorySome     float64   `json:"memory_some"`
	MemoryFull     float64   `json:"memory_full"`
	MemoryFullMax  float64   `json:"memory_full_max"`
	IOSome         float64   `json:"io_some"`
	IOFull         float64   `json:"io_full"`
	Pods           float64   `json:"pods"`
	Sessions       float64   `json:"sessions"`
}

// PressureReport is the nodes' pressure by hour over a window.
type PressureReport struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	Step  int       `json:"step"`
	Rows  []HourRow `json:"rows"`
}

// WaitRow is a group of waits, in seconds.
type WaitRow struct {
	Of  string  `json:"of"`
	N   int     `json:"n"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	Max float64 `json:"max"`
}

// PlaceRow is a pool's waits for a place: the time its pool was full,
// and the whole time pending (beside admission, a task waited for, a
// start that failed).
type PlaceRow struct {
	Pool    string  `json:"pool"`
	N       int     `json:"n"`
	Waited  int     `json:"waited"` // of N, those that waited for a place at all
	P50     float64 `json:"p50"`
	P95     float64 `json:"p95"`
	Max     float64 `json:"max"`
	Pending WaitRow `json:"pending"`
}

// RoomRow is an agent's waits for room among its sessions with a pod
// (sessions.maxLive): each start of a task's first session, and each
// wake, as lifecycle.session.starting records them.
type RoomRow struct {
	Agent  string  `json:"agent"`
	N      int     `json:"n"`
	Waited int     `json:"waited"` // of N, those that waited a second or more
	P50    float64 `json:"p50"`
	P95    float64 `json:"p95"`
	Max    float64 `json:"max"`
}

// Longest is one of the longest waits for a place.
type Longest struct {
	Task    string    `json:"task"`
	Pool    string    `json:"pool"`
	Place   float64   `json:"place"`
	Pending float64   `json:"pending"`
	Started time.Time `json:"started"`
}

// UnscheduledRow is a pod recorded as unscheduled, and when it was
// scheduled after all, if it was.
type UnscheduledRow struct {
	Unscheduled
	Scheduled time.Time `json:"scheduled,omitzero"`
	// Gone is when it was found deleted, or ended, before it was scheduled.
	Gone time.Time `json:"gone,omitzero"`
}

// WaitsReport is the waits over a window.
type WaitsReport struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	// Place: each start of a dispatcher's task, by pool.
	Place   []PlaceRow `json:"place"`
	Longest []Longest  `json:"longest,omitempty"`
	// Room: each session's start or wake, by agent.
	Room []RoomRow `json:"room"`
	// Scheduling: from a pod's making to its scheduling, by kind, of the
	// namespaces read; those made in the window not scheduled yet, and
	// those that went (deleted) unscheduled.
	Scheduling  []WaitRow        `json:"scheduling"`
	NotYet      int              `json:"not_yet"`
	Gone        int              `json:"gone"`
	Unscheduled []UnscheduledRow `json:"unscheduled,omitempty"`
	// Slots: each build slot granted, by what it was for, and the waiters
	// that gave up (slot.taken, slot.left).
	Slots      []WaitRow `json:"slots,omitempty"`
	SlotsLeft  int       `json:"slots_left"`
	SlotsTaken int       `json:"slots_taken"`
}
