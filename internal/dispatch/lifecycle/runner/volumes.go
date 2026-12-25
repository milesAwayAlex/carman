package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/cachetrim"
	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// NewVolume makes a volume for a session: session-ID the first time,
// session-ID-N after (a restore makes a new one). It gives the name.
func (r *Runner) NewVolume(ctx context.Context, sessionID string) (string, error) {
	if !validID.MatchString(sessionID) {
		return "", fmt.Errorf("%w: a session's id is lowercase hex digits and dashes; got %q", dispatch.ErrInvalid, sessionID)
	}
	for n := 1; n <= 20; n++ {
		name := "session-" + sessionID
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}
		err := r.makeVolume(ctx, name, sessionID)
		if err == nil {
			return name, nil
		}
		if !kube.IsStatus(err, http.StatusConflict) {
			return "", err
		}
	}
	return "", fmt.Errorf("session %s has twenty volumes already", sessionID)
}

// NewScratch makes a session's volume of the name given (session-...), for
// a job's steps to pass their work on: the archive's fetch, reduce and
// keep. One there already of the runner's is taken.
func (r *Runner) NewScratch(ctx context.Context, sessionID, name string) error {
	if !validID.MatchString(sessionID) || !strings.HasPrefix(name, "session-"+sessionID+"-") || len(name) > 63 {
		return fmt.Errorf("%w: a scratch volume is session-ID-..., 63 characters at most; got %q", dispatch.ErrInvalid, name)
	}
	err := r.makeVolume(ctx, name, sessionID)
	if kube.IsStatus(err, http.StatusConflict) {
		_, err = r.own(ctx, r.Kube.Path("persistentvolumeclaims")+"/"+name, "volume "+name, "session")
	}
	return err
}

// makeVolume makes a claim labelled as a session's volume.
func (r *Runner) makeVolume(ctx context.Context, name, sessionID string) error {
	size := r.VolumeSize
	if size == "" {
		size = "5Gi"
	}
	spec := map[string]any{
		"accessModes": []any{"ReadWriteOnce"},
		"resources":   map[string]any{"requests": map[string]any{"storage": size}},
	}
	if r.StorageClass != "" {
		spec["storageClassName"] = r.StorageClass
	}
	labels := map[string]any{LabelSession: kube.LabelValue(sessionID), LabelLifecycle: "session"}
	r.addOwnLabels(labels)
	pvc := map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": map[string]any{"name": name, "namespace": r.Kube.Namespace, "labels": labels,
			"annotations": map[string]any{"dispatcher/session": sessionID}},
		"spec": spec,
	}
	return r.Kube.Do(ctx, http.MethodPost, r.Kube.Path("persistentvolumeclaims"), pvc, nil)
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
	// Scratch is a claim mounted at /scratch in place of the empty
	// directory: how one job of a sequence passes its work to the next.
	Scratch string
	// Bare: the job reads what a session wrote, and its template must hand
	// it nothing (refused otherwise): no account token, no variable, envFrom
	// or volume of the template's, and none of the labels that admit a pod
	// to the egress proxy or the store's identity.
	Bare bool
	// WorkAgent names the session's agent for archive-reduce alone.
	WorkAgent string
}

// EnvJobStarted tells a volume job with a deadline when it was made, in
// Unix seconds: its activeDeadlineSeconds counts from the Job's start, not
// from its pod's, which may first wait for a node, its image or its volume.
const EnvJobStarted = "JOB_STARTED_AT"

// ScratchMount is where every volume job has its scratch directory: an
// empty one, or the claim VolumeJob.Scratch names.
const ScratchMount = "/scratch"

// EnvScratchLimit tells a volume job the size limit of its empty scratch
// directory, in bytes.
const EnvScratchLimit = "SESSION_SCRATCH_LIMIT"

// scratchLimit is the size limit of a volume job's empty scratch
// directory, on the node's disk: twice a session volume's size, room to
// read back a copy of a volume a little past its claim (local-path does
// not hold a volume to it). "" for none, when the size cannot be read.
func (r *Runner) scratchLimit() string {
	size := r.VolumeSize
	if size == "" {
		size = "5Gi"
	}
	n, err := cachetrim.ParseSize(size)
	if err != nil || n <= 0 {
		return ""
	}
	return strconv.FormatInt(2*n, 10)
}

// archiveWork finds the claim in the same template a wake uses (including
// a trial's prefix). Take only its name. A removed entry or missing claim
// leaves the reduce to name any unavailable lender instead of waiting on
// an unschedulable pod, or preventing an independent archive.
func (r *Runner) archiveWork(ctx context.Context, agent string) (claim, subPath string, err error) {
	if !r.Runs(agent) {
		return "", "", nil
	}
	class, err := r.class(ctx, agent)
	if err != nil {
		return "", "", err
	}
	tmpl, _, err := r.Starter.Template(ctx, class)
	if err != nil {
		return "", "", err
	}
	for _, raw := range asList(kube.Dig(tmpl, "spec", "template", "spec", "volumes")) {
		v, _ := raw.(map[string]any)
		switch v["name"] {
		case "work-from":
			subPath = "work"
		case "shared-work":
			subPath = ""
		default:
			continue
		}
		claim, _ = kube.Dig(v, "persistentVolumeClaim", "claimName").(string)
		if claim == "" {
			return "", "", fmt.Errorf("no claim for %s in %s", v["name"], class)
		}
		var pvc map[string]any
		err = r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("persistentvolumeclaims")+"/"+claim, nil, &pvc)
		if kube.IsStatus(err, http.StatusNotFound) {
			return "", "", nil
		}
		return claim, subPath, err
	}
	return "", "", nil
}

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
	if j.Bare {
		// Looked at as the template has it, before the job's own are added.
		if err := bare(tmplName, tmpl, podSpec); err != nil {
			return err
		}
	}
	c, _ := containers[0].(map[string]any)
	set := map[string]bool{}
	for _, e := range asList(c["env"]) {
		if m, ok := e.(map[string]any); ok {
			set[fmt.Sprint(m["name"])] = true
		}
	}
	env := map[string]string{"SESSION_SCRATCH": ScratchMount}
	limit := ""
	if j.Scratch == "" {
		// The empty directory is on the node's disk: bounded, and the
		// job told so (a read-back that would pass it is not started).
		limit = r.scratchLimit()
		if limit != "" {
			env[EnvScratchLimit] = limit
		}
	}
	if j.Session != "" {
		env["SESSION_ID"] = j.Session
	}
	if j.Volume != "" {
		env[EnvDir] = Mount
	}
	if _, ok := spec["activeDeadlineSeconds"]; ok {
		env[EnvJobStarted] = strconv.FormatInt(r.now().Unix(), 10)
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
	empty := map[string]any{}
	if limit != "" {
		empty["sizeLimit"] = limit
	}
	scratch := map[string]any{"name": "scratch", "emptyDir": empty}
	if j.Scratch != "" {
		scratch = map[string]any{"name": "scratch", "persistentVolumeClaim": map[string]any{"claimName": j.Scratch}}
	}
	volumes := append(asList(podSpec["volumes"]), scratch)
	if j.Volume != "" {
		mounts = append(mounts, map[string]any{"name": "session", "mountPath": Mount, "readOnly": j.ReadOnly})
		volumes = append(volumes, map[string]any{"name": "session",
			"persistentVolumeClaim": map[string]any{"claimName": j.Volume, "readOnly": j.ReadOnly}})
	}
	labels := map[string]any{LabelVolume: kube.LabelValue(j.Name), LabelLifecycle: kube.LifecycleVolumeJob}
	if j.WorkAgent != "" {
		if !j.Bare || !slices.Equal(j.Command, []string{"session-tier", "archive-reduce"}) {
			return fmt.Errorf("%w: only the bare archive reduce reads a work tree", dispatch.ErrInvalid)
		}
		claim, subPath, err := r.archiveWork(ctx, j.WorkAgent)
		if err != nil {
			return err
		}
		if claim != "" {
			// Never label this pod as an agent. No other part of a
			// standing home (including its transcripts) goes with it.
			labels["archive-agent"] = j.WorkAgent
			mount := map[string]any{"name": "lender", "mountPath": "/home/agent/work", "readOnly": true}
			if subPath != "" {
				mount["subPath"] = subPath
			}
			mounts = append(mounts, mount)
			volumes = append(volumes, map[string]any{"name": "lender",
				"persistentVolumeClaim": map[string]any{"claimName": claim, "readOnly": true}})
		}
	}
	c["volumeMounts"] = mounts
	podSpec["volumes"] = volumes
	podSpec["restartPolicy"] = "Never"
	spec["backoffLimit"] = 0
	if j.Session != "" {
		labels[LabelSession] = kube.LabelValue(j.Session)
	}
	r.addOwnLabels(labels)
	job := map[string]any{"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{"name": j.Name, "namespace": r.Kube.Namespace, "labels": labels}, "spec": spec}
	if pm, ok := spec["template"].(map[string]any); ok {
		addLabels(pm, labels)
	}
	r.Starter.HoldFinished(spec)
	err = r.Kube.Do(ctx, http.MethodPost, r.Kube.Path("jobs"), job, nil)
	if kube.IsStatus(err, http.StatusConflict) {
		return nil
	}
	return err
}

// bare refuses a template that would hand a job anything: an account
// token, a variable, envFrom or volume of its own, the node's network,
// processes or IPC, a label that admits its pod to the egress proxy
// (component agent) or to the store's identity.
func bare(name string, tmpl, podSpec map[string]any) error {
	refuse := func(why string) error {
		return fmt.Errorf("%w: the CronJob %s is not bare: %s", dispatch.ErrInvalid, name, why)
	}
	if podSpec["automountServiceAccountToken"] != false {
		return refuse("it does not say automountServiceAccountToken: false")
	}
	if len(asList(podSpec["volumes"])) > 0 || len(asList(podSpec["initContainers"])) > 0 {
		return refuse("it has volumes or init containers")
	}
	for _, k := range []string{"hostNetwork", "hostPID", "hostIPC"} {
		if v, _ := podSpec[k].(bool); v {
			// The node's network is outside every policy, its metadata server in reach.
			return refuse("it says " + k)
		}
	}
	for _, c := range asList(podSpec["containers"]) {
		m, _ := c.(map[string]any)
		if len(asList(m["env"])) > 0 || len(asList(m["envFrom"])) > 0 || len(asList(m["volumeMounts"])) > 0 {
			return refuse("a container has variables or mounts")
		}
	}
	labels, _ := kube.Dig(tmpl, "spec", "template", "metadata", "labels").(map[string]any)
	if _, ok := labels["app.kubernetes.io/component"]; ok {
		return refuse("its pods carry app.kubernetes.io/component, which admits them to the egress proxy")
	}
	if app := fmt.Sprint(labels["app"]); app == "session-tier" || app == "backup" {
		return refuse("its pods are labelled app: " + app + ", which may ask for the store's identity")
	}
	return nil
}

// failedLines is how many of the last lines of a failed volume job's
// termination message are its reason: the script's own line, or where it
// wrote none (it crashed) the end of its log, which kubelet keeps.
const failedLines = 8

// lastLines is the last n lines of a termination message.
func lastLines(msg string, n int) string {
	lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
	return strings.Join(lines[max(len(lines)-n, 0):], "\n")
}

// cutStart is the first word of a termination message that kubelet took
// from the end of a log (FallbackToLogsOnError keeps its last 2048 bytes),
// when it holds what is in an address's password or query: the log may
// have been cut there, after the "://" that would show it is one.
var cutStart = regexp.MustCompile(`^\S*[@?&=]\S*`)

// failedLines' last lines of a failed job's termination message, its first
// word taken out where the cut may have left part of a credential.
func failedTail(msg string) string {
	lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
	if len(lines) <= failedLines {
		lines[0] = cutStart.ReplaceAllString(lines[0], "...")
	}
	return lastLines(strings.Join(lines, "\n"), failedLines)
}

// ErrNoJob is a volume job that is not there: never made, or removed after
// it ended.
var ErrNoJob = errors.New("no such volume job")

// VolumeJobResult says whether a volume job has ended, its exit code and
// what it ended with (its termination message: what it wrote to
// /dev/termination-log, or else the end of its output): the last line of
// one that succeeded, its result; the last lines, failedLines at most, of
// one that failed, its reason.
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
				return true, t.ExitCode, "the step " + cs.Name + " failed: " + failedTail(t.Message), nil
			}
		}
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.State.Terminated; t != nil {
				if t.ExitCode != 0 {
					return true, t.ExitCode, failedTail(t.Message), nil
				}
				return true, t.ExitCode, lastLines(t.Message, 1), nil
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
		return true, -1, "the job failed and its pod is gone, with what it said (a Job past its deadline has its pod deleted)", nil
	}
	if ok, _ := kube.Dig(job, "status", "succeeded").(float64); ok > 0 {
		// Its result went with its pod: a line that is no result, so the
		// step reads it as failed and is tried again (review L5).
		return true, 0, "the job succeeded and its pod is gone, with its result", nil
	}
	return false, 0, "", nil
}

// addOwnLabels puts on what the runner makes the installation's labels and
// its client's selector's: a trial's dispatcher lists only what carries
// trial=NAME, and the trial's `down` deletes only that (ADR 0054), so a
// session's volume without it is one neither sees again.
func (r *Runner) addOwnLabels(labels map[string]any) {
	for k, v := range r.Labels {
		labels[k] = v
	}
	if r.Kube != nil {
		for k, v := range r.Kube.SelectorLabels() {
			labels[k] = v
		}
	}
}
