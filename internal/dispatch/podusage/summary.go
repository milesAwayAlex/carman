package podusage

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"carman/internal/cachetrim"
)

// Summary is what this package reads of a kubelet's stats summary
// (/stats/summary, the kubelet's v1alpha1 types): the node's CPU, memory
// and I/O with their pressure, and each pod's CPU and memory. The same
// figures the kubelet's /metrics/resource gives metrics-server, and so
// kubectl top.
type Summary struct {
	Node struct {
		NodeName string    `json:"nodeName"`
		CPU      *CPUStats `json:"cpu"`
		Memory   *MemStats `json:"memory"`
		IO       *IOStats  `json:"io"`
	} `json:"node"`
	Pods []PodStats `json:"pods"`
}

// PodStats is one pod's part of a summary.
type PodStats struct {
	PodRef struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		UID       string `json:"uid"`
	} `json:"podRef"`
	CPU    *CPUStats `json:"cpu"`
	Memory *MemStats `json:"memory"`
}

// CPUStats: UsageNanoCores is the kubelet's own rate over its last
// housekeeping interval; UsageCoreNanoSeconds is cumulative, so that two
// readings give the mean between them.
type CPUStats struct {
	Time                 time.Time `json:"time"`
	UsageNanoCores       *uint64   `json:"usageNanoCores"`
	UsageCoreNanoSeconds *uint64   `json:"usageCoreNanoSeconds"`
	PSI                  *PSI      `json:"psi"`
}

// MemStats: WorkingSetBytes is what the kubelet evicts on and kubectl top
// shows (usage less inactive file pages).
type MemStats struct {
	Time            time.Time `json:"time"`
	AvailableBytes  *uint64   `json:"availableBytes"`
	UsageBytes      *uint64   `json:"usageBytes"`
	WorkingSetBytes *uint64   `json:"workingSetBytes"`
	PSI             *PSI      `json:"psi"`
}

// IOStats is the node's I/O pressure.
type IOStats struct {
	Time time.Time `json:"time"`
	PSI  *PSI      `json:"psi"`
}

// PSI is Linux's pressure stall information for a resource: some (at
// least one runnable task stalled) and full (all of them).
type PSI struct {
	Some PSILine `json:"some"`
	Full PSILine `json:"full"`
}

// PSILine: Total is the microseconds stalled since boot; the averages are
// percentages over 10, 60 and 300 seconds.
type PSILine struct {
	Total  uint64  `json:"total"`
	Avg10  float64 `json:"avg10"`
	Avg60  float64 `json:"avg60"`
	Avg300 float64 `json:"avg300"`
}

// Cores parses a CPU quantity as the API writes it ("6", "5800m").
func Cores(q string) (float64, error) {
	q = strings.TrimSpace(q)
	if m, ok := strings.CutSuffix(q, "m"); ok {
		v, err := strconv.ParseFloat(m, 64)
		if err != nil || v < 0 {
			return 0, fmt.Errorf("not a CPU quantity: %q", q)
		}
		return v / 1000, nil
	}
	v, err := strconv.ParseFloat(q, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("not a CPU quantity: %q", q)
	}
	return v, nil
}

// Bytes parses a memory quantity as the API writes it ("20373484Ki").
func Bytes(q string) (int64, error) { return cachetrim.ParseSize(q) }

// cpuCores is the mean cores between two readings of a cumulative
// counter, or the kubelet's own rate where there is no earlier reading
// of it, the counter went back (a new cgroup), or no time passed.
func cpuCores(now *CPUStats, before *cpuMark) (float64, cpuMark, bool) {
	if now == nil || (now.UsageCoreNanoSeconds == nil && now.UsageNanoCores == nil) {
		return 0, cpuMark{}, false
	}
	var mark cpuMark
	if now.UsageCoreNanoSeconds != nil {
		mark = cpuMark{Total: *now.UsageCoreNanoSeconds, At: now.Time}
		if before != nil && *now.UsageCoreNanoSeconds >= before.Total && now.Time.After(before.At) {
			return float64(*now.UsageCoreNanoSeconds-before.Total) / float64(now.Time.Sub(before.At).Nanoseconds()), mark, true
		}
	}
	if now.UsageNanoCores != nil {
		return float64(*now.UsageNanoCores) / 1e9, mark, true
	}
	return 0, mark, false
}

// cpuMark is a cumulative CPU counter when it was read.
type cpuMark struct {
	Total uint64
	At    time.Time
}

// share is the share of time (0 to 1) a PSI line stalled between two
// readings of its total (microseconds), or its 60-second average where
// there is no earlier reading, the total went back, or no time passed.
func share(now PSILine, at time.Time, before *psiMark) float64 {
	if before != nil && now.Total >= before.Total && at.After(before.At) {
		return min(float64(now.Total-before.Total)/float64(at.Sub(before.At).Microseconds()), 1)
	}
	return min(now.Avg60/100, 1)
}

// psiMark is a PSI total when it was read.
type psiMark struct {
	Total uint64
	At    time.Time
}
