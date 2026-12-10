package podusage

import (
	"strings"
	"time"
)

// Pod is what this package reads of a pod from the API server.
type Pod struct {
	Metadata struct {
		Name              string            `json:"name"`
		Namespace         string            `json:"namespace"`
		UID               string            `json:"uid"`
		Labels            map[string]string `json:"labels"`
		CreationTimestamp time.Time         `json:"creationTimestamp"`
		OwnerReferences   []struct {
			Kind       string `json:"kind"`
			Name       string `json:"name"`
			Controller *bool  `json:"controller"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Status struct {
		Phase      string `json:"phase"`
		Conditions []struct {
			Type               string    `json:"type"`
			Status             string    `json:"status"`
			Reason             string    `json:"reason"`
			Message            string    `json:"message"`
			LastTransitionTime time.Time `json:"lastTransitionTime"`
		} `json:"conditions"`
	} `json:"status"`
}

// The kinds of pod.
const (
	KindSession  = "session"  // a lifecycle session's pod (ADR 0099)
	KindRunner   = "runner"   // the session runner's own: a volume's copy or move
	KindRun      = "run"      // a run of a dispatcher's task, or an agent's scheduled job
	KindStanding = "standing" // a standing agent's pod (ADR 0034)
	KindService  = "service"  // anything else of the installation's namespace
	KindTrial    = "trial"    // a trial installation's pod in the sandbox (ADR 0054)
	KindSandbox  = "sandbox"  // what agents run in the sandbox (ADR 0037)
	KindOther    = "other"    // a namespace whose pods are not read
)

// Owner is whom a pod is for, as far as it can be derived: from the
// labels the dispatcher, the chart and the sandbox's admission policies
// write, the pod's controller, and the dispatcher's records of its
// sessions. Where something could not be derived Unknown says why; a
// field is never filled by a guess from a name.
type Owner struct {
	Kind    string `json:"kind"`
	Agent   string `json:"agent,omitempty"`
	Session string `json:"session,omitempty"`
	// Task is the lifecycle task a session belongs to (dispatcher task
	// show), from the dispatcher's records.
	Task  string `json:"task,omitempty"`
	Trial string `json:"trial,omitempty"`
	// Object is the pod's controller (StatefulSet/NAME, ReplicaSet/NAME,
	// Job/NAME, DaemonSet/NAME), or the dispatcher's task a run is of
	// (task/ID).
	Object  string `json:"object,omitempty"`
	Unknown string `json:"unknown,omitempty"`
}

// The labels read.
const (
	labelAgent     = "agent"
	labelSession   = "session"
	labelLifecycle = "lifecycle"
	labelTask      = "dispatcher/task"
	labelTrial     = "trial"
	// LabelMadeBy is the pod whose token made an object in the sandbox,
	// as the sandbox's admission policy writes it (ADR new-sandbox-owners).
	LabelMadeBy = "made-by/pod-uid"
)

// Why an owner is not known.
const (
	UnknownNotRead   = "the dispatcher does not read the pods of this namespace"
	UnknownNotListed = "not in its namespace's listing (made or ended between the two readings, or not the installation's by its selector)"
	UnknownNoList    = "its namespace's pods could not be listed"
	UnknownNoMaker   = "no maker on the pod (made-by/pod-uid): made before the sandbox's admission policy, or by a controller"
	UnknownMakerGone = "its maker pod (made-by/pod-uid) is not among the pods read"
	UnknownNoSession = "its session is not in the dispatcher's records"
	UnknownNoOwner   = "no controller and no label of the dispatcher's"
)

// SessionOf is what the dispatcher's records say of a session.
type SessionOf struct {
	Agent string
	Task  string
}

// controller is the pod's controller as KIND/NAME (a ReplicaSet as
// itself, not its Deployment).
func controller(p Pod) string {
	refs := p.Metadata.OwnerReferences
	if len(refs) == 0 {
		return ""
	}
	r := refs[0]
	for _, c := range refs {
		if c.Controller != nil && *c.Controller {
			r = c
			break
		}
	}
	// The ReplicaSet's own Deployment is not read: its name is not taken
	// apart for one.
	return r.Kind + "/" + r.Name
}

// ownerOf is a listed pod's owner from its own labels and controller;
// makers are the pods read, by UID, for the sandbox's. Sessions and tasks
// are filled in from the records afterwards (withRecords).
func ownerOf(p Pod, home string, makers map[string]Pod) Owner {
	l := p.Metadata.Labels
	o := Owner{Object: controller(p)}
	if p.Metadata.Namespace != home {
		// The maker, which the sandbox's admission policy writes, comes
		// first: what else a sandbox pod's labels say, whoever made it
		// wrote. A trial's pods name their trial (and, with no maker,
		// their agent) themselves (ADR 0113), as its meter reads them.
		o.Kind, o.Trial = KindSandbox, l[labelTrial]
		if o.Trial != "" {
			o.Kind = KindTrial
		}
		switch {
		case l[LabelMadeBy] != "":
			maker, ok := makers[l[LabelMadeBy]]
			if !ok {
				o.Unknown = UnknownMakerGone
				return o
			}
			m := ownerOf(maker, home, nil)
			o.Agent, o.Session = m.Agent, m.Session
			if o.Trial == "" {
				o.Trial = m.Trial
			}
			if o.Agent == "" && o.Session == "" && m.Trial == "" {
				o.Unknown = "its maker pod is " + m.Kind + " " + m.Object
			}
		case o.Trial != "":
			o.Agent = l[labelAgent]
		default:
			o.Unknown = UnknownNoMaker
		}
		return o
	}
	switch {
	case l[labelLifecycle] == "session" && l[labelSession] != "":
		o.Kind, o.Agent, o.Session = KindSession, l[labelAgent], l[labelSession]
	case l[labelLifecycle] != "":
		o.Kind, o.Session = KindRunner, l[labelSession]
	case l[labelTask] != "":
		o.Kind, o.Agent, o.Object = KindRun, l[labelAgent], "task/"+l[labelTask]
	case l[labelAgent] != "" && strings.HasPrefix(o.Object, "StatefulSet/"):
		o.Kind, o.Agent = KindStanding, l[labelAgent]
	case l[labelAgent] != "":
		o.Kind, o.Agent = KindRun, l[labelAgent]
	default:
		o.Kind = KindService
		if o.Object == "" {
			o.Unknown = UnknownNoOwner
		}
	}
	return o
}

// withRecords fills a session's agent and task from the dispatcher's
// records, which the session's pod's labels do not carry.
func withRecords(o Owner, sessions map[string]SessionOf) Owner {
	if o.Session == "" {
		return o
	}
	s, ok := sessions[o.Session]
	if !ok {
		if o.Unknown == "" && (o.Kind == KindSession || o.Kind == KindRunner) {
			o.Unknown = UnknownNoSession
		}
		return o
	}
	if o.Agent == "" {
		o.Agent = s.Agent
	}
	o.Task = s.Task
	return o
}

// scheduled says when the pod was scheduled, or, while it is not, the
// scheduler's reason and message (PodScheduled False).
func scheduled(p Pod) (at time.Time, reason, message string) {
	for _, c := range p.Status.Conditions {
		if c.Type != "PodScheduled" {
			continue
		}
		if c.Status == "True" {
			return c.LastTransitionTime, "", ""
		}
		return time.Time{}, c.Reason, c.Message
	}
	return time.Time{}, "", ""
}
