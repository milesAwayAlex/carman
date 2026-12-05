package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// NewVolume makes a volume for a session: session-ID the first time,
// session-ID-N after (a restore makes a new one). It gives the name.
func (r *Runner) NewVolume(ctx context.Context, sessionID string) (string, error) {
	if !validID.MatchString(sessionID) {
		return "", fmt.Errorf("%w: a session's id is lowercase hex digits and dashes; got %q", dispatch.ErrInvalid, sessionID)
	}
	size := r.VolumeSize
	if size == "" {
		size = "5Gi"
	}
	for n := 1; n <= 20; n++ {
		name := "session-" + sessionID
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}
		spec := map[string]any{
			"accessModes": []any{"ReadWriteOnce"},
			"resources":   map[string]any{"requests": map[string]any{"storage": size}},
		}
		if r.StorageClass != "" {
			spec["storageClassName"] = r.StorageClass
		}
		labels := map[string]any{LabelSession: kube.LabelValue(sessionID), LabelLifecycle: "session"}
		for k, v := range r.Labels {
			labels[k] = v
		}
		pvc := map[string]any{
			"apiVersion": "v1", "kind": "PersistentVolumeClaim",
			"metadata": map[string]any{"name": name, "namespace": r.Kube.Namespace, "labels": labels,
				"annotations": map[string]any{"dispatcher/session": sessionID}},
			"spec": spec,
		}
		err := r.Kube.Do(ctx, http.MethodPost, r.Kube.Path("persistentvolumeclaims"), pvc, nil)
		if err == nil {
			return name, nil
		}
		if !kube.IsStatus(err, http.StatusConflict) {
			return "", err
		}
	}
	return "", fmt.Errorf("session %s has twenty volumes already", sessionID)
}

var validID = regexp.MustCompile(`^[0-9a-f][0-9a-f-]{7,62}$`)

// ErrNotOurs is an object the runner was asked to delete that is not
// labelled as one it makes. It is left alone.
var ErrNotOurs = errors.New("not labelled as a session's object")

// DeleteVolume removes a session's volume: a claim named session-... and
// labelled lifecycle=session, any other refused (ErrNotOurs). One that is
// gone already is not an error. A volume a pod mounts is refused. The
// runner's ended pods that mount it go first, with their Jobs: an ended
// pod holds a claim from being deleted until it is gone.
func (r *Runner) DeleteVolume(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, "session-") {
		return fmt.Errorf("%w: %s is not a session's volume", ErrNotOurs, name)
	}
	path := r.Kube.Path("persistentvolumeclaims") + "/" + name
	uid, err := r.own(ctx, path, "volume "+name, "session")
	if err != nil || uid == "" {
		return err
	}
	pods, err := r.podsOnVolume(ctx, name)
	if err != nil {
		return err
	}
	for _, p := range pods {
		if !p.ended() {
			return fmt.Errorf("volume %s is mounted by pod %s", name, p.Metadata.Name)
		}
	}
	for _, p := range pods {
		if l := p.Metadata.Labels[LabelLifecycle]; l != "session" && l != "volume-job" {
			continue // not the runner's: left to whoever made it
		}
		var err error
		if job := p.Metadata.Labels["job-name"]; job != "" {
			err = r.DeleteJob(ctx, job)
		} else {
			err = r.deleteOwn(ctx, r.Kube.Path("pods")+"/"+p.Metadata.Name, "pod "+p.Metadata.Name, "session", "volume-job")
		}
		if err != nil {
			return fmt.Errorf("volume %s: the ended pod %s that mounts it: %w", name, p.Metadata.Name, err)
		}
	}
	return r.deleteUID(ctx, path, uid)
}

// Object is a session's volume (labelled lifecycle=session) or a volume
// job (lifecycle=volume-job), as the cluster lists it.
type Object struct {
	Volume  bool
	Name    string
	Session string
	Created time.Time
}

// Objects lists the session volumes and volume jobs of the namespace.
func (r *Runner) Objects(ctx context.Context) ([]Object, error) {
	if r.Kube == nil {
		return nil, errors.New("the runner has no cluster client")
	}
	var out []Object
	for _, k := range []struct {
		resource, lifecycle string
	}{{"persistentvolumeclaims", "session"}, {"jobs", "volume-job"}} {
		var list struct {
			Items []struct {
				Metadata struct {
					Name    string            `json:"name"`
					Created time.Time         `json:"creationTimestamp"`
					Labels  map[string]string `json:"labels"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.List(k.resource, LabelLifecycle+"="+k.lifecycle), nil, &list); err != nil {
			return nil, err
		}
		for _, it := range list.Items {
			out = append(out, Object{Volume: k.resource == "persistentvolumeclaims", Name: it.Metadata.Name,
				Session: it.Metadata.Labels[LabelSession], Created: it.Metadata.Created})
		}
	}
	return out, nil
}

// DeleteJob ends a Job of the runner's (labelled lifecycle=session or
// volume-job) and its pods, or removes one that ended; any other Job is
// refused (ErrNotOurs), and one that is gone is not an error.
func (r *Runner) DeleteJob(ctx context.Context, name string) error {
	return r.deleteOwn(ctx, r.Kube.Path("jobs")+"/"+name, "job "+name, "session", "volume-job")
}

// deleteOwn deletes the object at path if its lifecycle label is one of
// kinds, and refuses it otherwise.
func (r *Runner) deleteOwn(ctx context.Context, path, what string, kinds ...string) error {
	uid, err := r.own(ctx, path, what, kinds...)
	if err != nil || uid == "" {
		return err
	}
	return r.deleteUID(ctx, path, uid)
}

// own reads the object at path and gives its uid if its lifecycle label is
// one of kinds; "" when it is gone; ErrNotOurs otherwise.
func (r *Runner) own(ctx context.Context, path, what string, kinds ...string) (string, error) {
	if r.Kube == nil {
		return "", errors.New("the runner has no cluster client")
	}
	var o struct {
		Metadata struct {
			UID    string            `json:"uid"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	err := r.Kube.Do(ctx, http.MethodGet, path, nil, &o)
	if kube.IsStatus(err, http.StatusNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if l := o.Metadata.Labels[LabelLifecycle]; !slices.Contains(kinds, l) {
		return "", fmt.Errorf("%w: %s is labelled lifecycle=%q", ErrNotOurs, what, l)
	}
	if o.Metadata.UID == "" {
		return "", fmt.Errorf("%s has no uid", what)
	}
	return o.Metadata.UID, nil
}

// deleteUID deletes the object at path only while it is the one read (its
// uid), not one made again under its name since.
func (r *Runner) deleteUID(ctx context.Context, path, uid string) error {
	err := r.Kube.Do(ctx, http.MethodDelete, path, map[string]any{"apiVersion": "v1", "kind": "DeleteOptions",
		"propagationPolicy": "Background", "preconditions": map[string]any{"uid": uid}}, nil)
	if kube.IsStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

type volumePod struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Volumes []struct {
			PVC *struct {
				ClaimName string `json:"claimName"`
			} `json:"persistentVolumeClaim"`
		} `json:"volumes"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

func (p volumePod) ended() bool { return p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" }

// podsOnVolume is every pod of the namespace that mounts the volume, ended
// or not: whatever mounts it holds it, not only the dispatcher's.
func (r *Runner) podsOnVolume(ctx context.Context, volume string) ([]volumePod, error) {
	var list struct {
		Items []volumePod `json:"items"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("pods"), nil, &list); err != nil {
		return nil, err
	}
	var on []volumePod
	for _, p := range list.Items {
		for _, v := range p.Spec.Volumes {
			if v.PVC != nil && v.PVC.ClaimName == volume {
				on = append(on, p)
				break
			}
		}
	}
	return on, nil
}

// PodOnVolume is a pod of the namespace that mounts the volume and has not
// ended (pending or running); "" when there is none.
func (r *Runner) PodOnVolume(ctx context.Context, volume string) (string, error) {
	pods, err := r.podsOnVolume(ctx, volume)
	if err != nil {
		return "", err
	}
	for _, p := range pods {
		if !p.ended() {
			return p.Metadata.Name, nil
		}
	}
	return "", nil
}

// VolumeJob is a job run on a session's volume, for the storage tiers: a
// copy to the store, a restore, an archive.
type VolumeJob struct {
	// Template is the CronJob whose job template it is made from
	// ("session-tier" when empty): the image, account, proxy and secrets
	// are its.
	Template string
	// Name is the Job's, and makes the call idempotent.
	Name    string
	Session string
	// Volume is mounted at /session, read-only when ReadOnly; "" for none.
	Volume   string
	ReadOnly bool
	// Env is added to the first container's; a variable the template
	// sets is refused.
	Env map[string]string
	// Command replaces the first container's command; its arguments are
	// emptied.
	Command []string
	// Before are run first, in order, each to its end, as init containers.
	Before []Step
}

// Step is a container a volume job runs before its own.
type Step struct {
	Name    string
	Command []string
	// Bare: the step is given nothing of the template's but its image,
	// resources and security context: no environment but SESSION_SCRATCH,
	// no mount but /scratch, and the pod no account token. For a step that
	// reads what a session wrote, out of reach of the job's credentials.
	Bare bool
}

// ScratchMount is the empty directory every volume job has, and all its
// steps share.
const ScratchMount = "/scratch"

// RunOnVolume makes a VolumeJob's Job, unless one of that name is there.
func (r *Runner) RunOnVolume(ctx context.Context, j VolumeJob) error {
	if j.Name == "" || len(j.Name) > 63 || len(j.Command) == 0 {
		return fmt.Errorf("%w: a volume job needs a name (63 characters at most) and a command", dispatch.ErrInvalid)
	}
	var existing map[string]any
	err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("jobs")+"/"+j.Name, nil, &existing)
	if err == nil {
		if lv, _ := kube.Dig(existing, "metadata", "labels", LabelVolume).(string); lv == "" {
			return fmt.Errorf("a job named %s exists and is not a volume job", j.Name)
		}
		return nil
	}
	if !kube.IsStatus(err, http.StatusNotFound) {
		return err
	}
	tmplName := j.Template
	if tmplName == "" {
		tmplName = "session-tier"
	}
	tmpl, _, err := r.Starter.Template(ctx, tmplName)
	if err != nil {
		return err
	}
	spec, _ := tmpl["spec"].(map[string]any)
	podSpec, _ := kube.Dig(spec, "template", "spec").(map[string]any)
	containers := asList(kube.Dig(podSpec, "containers"))
	if spec == nil || podSpec == nil || len(containers) == 0 {
		return fmt.Errorf("the CronJob %s's job template has no pod or container", tmplName)
	}
	c, _ := containers[0].(map[string]any)
	set := map[string]bool{}
	for _, e := range asList(c["env"]) {
		if m, ok := e.(map[string]any); ok {
			set[fmt.Sprint(m["name"])] = true
		}
	}
	env := map[string]string{"SESSION_SCRATCH": ScratchMount}
	if j.Session != "" {
		env["SESSION_ID"] = j.Session
	}
	if j.Volume != "" {
		env[EnvDir] = Mount
	}
	for k, v := range j.Env {
		if set[k] {
			return fmt.Errorf("%w: the template %s sets %s itself", dispatch.ErrInvalid, tmplName, k)
		}
		env[k] = v
	}
	setEnv(c, env)
	cmd := make([]any, len(j.Command))
	for i, a := range j.Command {
		cmd[i] = a
	}
	c["command"] = cmd
	delete(c, "args")
	c["terminationMessagePolicy"] = "FallbackToLogsOnError"
	mounts := append(asList(c["volumeMounts"]), map[string]any{"name": "scratch", "mountPath": ScratchMount})
	volumes := append(asList(podSpec["volumes"]), map[string]any{"name": "scratch", "emptyDir": map[string]any{}})
	if j.Volume != "" {
		mounts = append(mounts, map[string]any{"name": "session", "mountPath": Mount, "readOnly": j.ReadOnly})
		volumes = append(volumes, map[string]any{"name": "session",
			"persistentVolumeClaim": map[string]any{"claimName": j.Volume, "readOnly": j.ReadOnly}})
	}
	c["volumeMounts"] = mounts
	podSpec["volumes"] = volumes
	if err := addSteps(podSpec, c, j.Before); err != nil {
		return err
	}
	podSpec["restartPolicy"] = "Never"
	spec["backoffLimit"] = 0
	labels := map[string]any{LabelVolume: kube.LabelValue(j.Name), LabelLifecycle: "volume-job"}
	if j.Session != "" {
		labels[LabelSession] = kube.LabelValue(j.Session)
	}
	for k, v := range r.Labels {
		labels[k] = v
	}
	job := map[string]any{"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{"name": j.Name, "namespace": r.Kube.Namespace, "labels": labels}, "spec": spec}
	if pm, ok := spec["template"].(map[string]any); ok {
		addLabels(pm, labels)
	}
	err = r.Kube.Do(ctx, http.MethodPost, r.Kube.Path("jobs"), job, nil)
	if kube.IsStatus(err, http.StatusConflict) {
		return nil
	}
	return err
}

// addSteps puts a job's steps before its container c, as init containers.
func addSteps(podSpec, c map[string]any, steps []Step) error {
	if len(steps) == 0 {
		return nil
	}
	inits := asList(podSpec["initContainers"])
	bare := false
	for _, st := range steps {
		if st.Name == "" || st.Name == c["name"] || len(st.Command) == 0 {
			return fmt.Errorf("%w: a volume job's step needs a name of its own and a command", dispatch.ErrInvalid)
		}
		var ic map[string]any
		if st.Bare {
			bare = true
			ic = map[string]any{"name": st.Name, "image": c["image"], "workingDir": ScratchMount,
				"env":          []any{map[string]any{"name": "SESSION_SCRATCH", "value": ScratchMount}},
				"volumeMounts": []any{map[string]any{"name": "scratch", "mountPath": ScratchMount}}}
			for _, k := range []string{"imagePullPolicy", "resources", "securityContext"} {
				if v, ok := c[k]; ok {
					ic[k] = v
				}
			}
		} else {
			b, err := json.Marshal(c)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(b, &ic); err != nil {
				return err
			}
			ic["name"] = st.Name
			delete(ic, "args")
			// What an init container may not have.
			for _, k := range []string{"lifecycle", "livenessProbe", "readinessProbe", "startupProbe"} {
				delete(ic, k)
			}
		}
		cmd := make([]any, len(st.Command))
		for i, a := range st.Command {
			cmd[i] = a
		}
		ic["command"] = cmd
		ic["terminationMessagePolicy"] = "FallbackToLogsOnError"
		inits = append(inits, ic)
	}
	podSpec["initContainers"] = inits
	if bare {
		// Nothing of the cluster's for the bare step: no token, no
		// variables naming the namespace's services.
		podSpec["automountServiceAccountToken"] = false
		podSpec["enableServiceLinks"] = false
		delete(podSpec, "shareProcessNamespace")
	}
	return nil
}

// ErrNoJob is a volume job that is not there: never made, or removed after
// it ended.
var ErrNoJob = errors.New("no such volume job")

// VolumeJobResult says whether a volume job has ended, its exit code and
// what it ended with (its termination message: what it wrote to
// /dev/termination-log, or else the end of its output).
func (r *Runner) VolumeJobResult(ctx context.Context, name string) (done bool, code int, last string, err error) {
	type status struct {
		Name  string `json:"name"`
		State struct {
			Terminated *struct {
				ExitCode int    `json:"exitCode"`
				Message  string `json:"message"`
			} `json:"terminated"`
		} `json:"state"`
	}
	var list struct {
		Items []struct {
			Status struct {
				InitContainerStatuses []status `json:"initContainerStatuses"`
				ContainerStatuses     []status `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.List("pods", "job-name="+name), nil, &list); err != nil {
		return false, 0, "", err
	}
	for _, p := range list.Items {
		// A step that failed ends the job: its own container never runs.
		for _, cs := range p.Status.InitContainerStatuses {
			if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
				lines := strings.Split(strings.TrimRight(t.Message, "\n"), "\n")
				return true, t.ExitCode, "the step " + cs.Name + " failed: " + lines[len(lines)-1], nil
			}
		}
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.State.Terminated; t != nil {
				lines := strings.Split(strings.TrimRight(t.Message, "\n"), "\n")
				return true, t.ExitCode, lines[len(lines)-1], nil
			}
		}
	}
	var job map[string]any
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("jobs")+"/"+name, nil, &job); kube.IsStatus(err, http.StatusNotFound) {
		return false, 0, "", fmt.Errorf("%w: %s", ErrNoJob, name)
	} else if err != nil {
		return false, 0, "", err
	}
	if failed, _ := kube.Dig(job, "status", "failed").(float64); failed > 0 {
		return true, -1, "the job failed and its pod is gone", nil
	}
	return false, 0, "", nil
}
