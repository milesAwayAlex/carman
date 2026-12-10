package owners

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/kube"
)

// Kube lists through the cluster's API as the dispatcher's account: the
// sandbox's kinds through its Role there (dispatcher-reads-the-sandbox),
// its own namespace's pods and workloads through its own Role.
type Kube struct {
	Client  *kube.Client // any namespace: the paths name theirs
	Sandbox string
	Home    string
}

// The kinds listed, by path below /api/v1 or /apis/GROUP/VERSION:
// dependents before their owners (pods, then the ReplicaSets and Jobs that
// make them, then the Deployments and CronJobs that make those; a claim
// before the StatefulSet whose template made it). What is made while a
// pass lists is then listed with whatever made it, made before it; an
// owner made after its dependent was listed leaves no dependent alone.
var (
	sandboxKinds = []struct{ group, resource, kind string }{
		{"v1", "pods", "Pod"},
		{"v1", "persistentvolumeclaims", "PersistentVolumeClaim"},
		{"v1", "services", "Service"},
		{"apps/v1", "replicasets", "ReplicaSet"},
		{"batch/v1", "jobs", "Job"},
		{"apps/v1", "deployments", "Deployment"},
		{"apps/v1", "statefulsets", "StatefulSet"},
		{"batch/v1", "cronjobs", "CronJob"},
	}
	homeKinds = []struct{ group, resource, kind string }{
		{"v1", "pods", "Pod"},
		{"apps/v1", "replicasets", "ReplicaSet"},
		{"batch/v1", "jobs", "Job"},
		{"apps/v1", "deployments", "Deployment"},
		{"apps/v1", "statefulsets", "StatefulSet"},
		{"batch/v1", "cronjobs", "CronJob"},
	}
)

func listPath(group, ns, resource string) string {
	if group == "v1" {
		return "/api/v1/namespaces/" + ns + "/" + resource
	}
	return "/apis/" + group + "/namespaces/" + ns + "/" + resource
}

// List reads the sandbox first and the home namespace after, for the same
// reason: a pod that made something listed in the sandbox is then listed
// too, unless it has gone.
func (k Kube) List(ctx context.Context) (Listing, error) {
	var l Listing
	var err error
	if l.Sandbox, err = k.list(ctx, k.Sandbox, sandboxKinds); err != nil {
		return Listing{}, err
	}
	if l.Home, err = k.list(ctx, k.Home, homeKinds); err != nil {
		return Listing{}, err
	}
	return l, nil
}

func (k Kube) list(ctx context.Context, ns string, kinds []struct{ group, resource, kind string }) ([]Object, error) {
	var out []Object
	for _, kd := range kinds {
		var l struct {
			Items []item `json:"items"`
		}
		if err := k.Client.Do(ctx, http.MethodGet, listPath(kd.group, ns, kd.resource), nil, &l); err != nil {
			return nil, fmt.Errorf("listing %s in %s: %w", kd.resource, ns, err)
		}
		for _, it := range l.Items {
			out = append(out, it.object(kd.kind, ns))
		}
	}
	return out, nil
}

type resources struct {
	Requests map[string]string `json:"requests"`
}

type container struct {
	Resources resources `json:"resources"`
}

type item struct {
	Metadata struct {
		Name        string            `json:"name"`
		UID         string            `json:"uid"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Owners      []Ref             `json:"ownerReferences"`
		Created     time.Time         `json:"creationTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Containers     []container `json:"containers"`
		InitContainers []container `json:"initContainers"`
		Resources      resources   `json:"resources"` // a claim's
		ClaimTemplates []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"volumeClaimTemplates"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

func (it item) object(kind, ns string) Object {
	m := it.Metadata
	o := Object{Kind: kind, Namespace: ns, Name: m.Name, UID: m.UID, Labels: m.Labels, Annotations: m.Annotations, Owners: m.Owners, Created: m.Created}
	switch kind {
	case "Pod":
		o.Phase = it.Status.Phase
		o.CPU, o.Memory = podRequests(it.Spec.Containers, it.Spec.InitContainers)
	case "PersistentVolumeClaim":
		if q, ok := Quantity(it.Spec.Resources.Requests["storage"]); ok {
			o.Storage = int64(q)
		}
	case "StatefulSet":
		for _, t := range it.Spec.ClaimTemplates {
			o.ClaimTemplates = append(o.ClaimTemplates, t.Metadata.Name)
		}
	}
	return o
}

// podRequests is what a pod asks for, as the scheduler counts it: its
// containers together, or its largest init container where that is more.
func podRequests(cs, inits []container) (cpu, mem int64) {
	sum := func(c container) (int64, int64) {
		var a, b int64
		if q, ok := Quantity(c.Resources.Requests["cpu"]); ok {
			a = int64(math.Round(q * 1000))
		}
		if q, ok := Quantity(c.Resources.Requests["memory"]); ok {
			b = int64(q)
		}
		return a, b
	}
	for _, c := range cs {
		a, b := sum(c)
		cpu, mem = cpu+a, mem+b
	}
	for _, c := range inits {
		a, b := sum(c)
		cpu, mem = max(cpu, a), max(mem, b)
	}
	return cpu, mem
}

// Quantity reads a Kubernetes quantity (500m, 1.5, 512Mi, 1G, 1e3) as a
// number of its unit.
func Quantity(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	mult := 1.0
	for _, u := range []struct {
		suffix string
		m      float64
	}{
		{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50}, {"Ei", 1 << 60},
		{"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15}, {"E", 1e18},
	} {
		if rest, ok := strings.CutSuffix(s, u.suffix); ok {
			s, mult = rest, u.m
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v * mult, true
}
