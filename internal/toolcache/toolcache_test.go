package toolcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

var now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// fakeRelease is a release the fake code host serves.
type fakeRelease struct {
	tag        string
	age        time.Duration
	prerelease bool
	draft      bool
	assets     map[string][]byte
}

// host is a fake code host: GitHub's releases API for one repository,
// whose asset downloads are redirected to a storage host of their own,
// as the real one does.
type host struct {
	mu       sync.Mutex
	releases []fakeRelease
	api      *httptest.Server
	storage  *httptest.Server
	asked    []string
}

func newHost(t *testing.T, rs ...fakeRelease) *host {
	h := &host{releases: rs}
	h.storage = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		for _, rel := range h.list() {
			if b, ok := rel.assets[name]; ok && rel.tag == tag {
				w.Write(b)
				return
			}
		}
		http.NotFound(w, r)
	}))
	h.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.asked = append(h.asked, r.URL.RequestURI())
		h.mu.Unlock()
		const base = "/repos/acme/tool/releases"
		p := r.URL.Path
		switch {
		case p == base:
			var out []map[string]any
			for _, rel := range h.list() {
				out = append(out, h.json(rel))
			}
			json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(p, base+"/tags/"):
			for _, rel := range h.list() {
				if rel.tag == strings.TrimPrefix(p, base+"/tags/") && !rel.draft {
					json.NewEncoder(w).Encode(h.json(rel))
					return
				}
			}
			http.NotFound(w, r)
		case strings.HasPrefix(p, base+"/assets/"):
			if r.Header.Get("Accept") != "application/octet-stream" {
				http.Error(w, "wants Accept: application/octet-stream", http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, h.storage.URL+"/"+strings.TrimPrefix(p, base+"/assets/"), http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() { h.api.Close(); h.storage.Close() })
	return h
}

func (h *host) list() []fakeRelease {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.releases)
}

func (h *host) add(rs ...fakeRelease) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.releases = append(rs, h.releases...)
}

func (h *host) json(rel fakeRelease) map[string]any {
	var assets []map[string]any
	for name := range rel.assets {
		assets = append(assets, map[string]any{"name": name,
			"url": h.api.URL + "/repos/acme/tool/releases/assets/" + rel.tag + "/" + name})
	}
	return map[string]any{"tag_name": rel.tag, "draft": rel.draft, "prerelease": rel.prerelease,
		"published_at": now.Add(-rel.age).Format(time.RFC3339), "assets": assets}
}

// binary is a tool that says its version, or fails with status 3.
func binary(version string, ok bool) []byte {
	if !ok {
		return []byte("#!/bin/sh\necho broken >&2\nexit 3\n")
	}
	return []byte("#!/bin/sh\necho tool " + version + "\n")
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// rel is a release of the tool with its binary for both architectures and
// a SHA256SUMS that lists them; wrong makes the list's sum wrong.
func rel(version string, age time.Duration, ok, wrong bool) fakeRelease {
	b := binary(version, ok)
	s := sum(b)
	if wrong {
		s = sum([]byte("something else"))
	}
	return fakeRelease{tag: "tool-v" + version, age: age, assets: map[string][]byte{
		"tool-linux-amd64": b, "tool-linux-arm64": b,
		"SHA256SUMS": []byte(fmt.Sprintf("%s  tool-linux-amd64\n%s *tool-linux-arm64\n", s, s)),
	}}
}

func config(h *host, mod func(*Tool)) Config {
	t := Tool{Name: "tool", Repository: "acme/tool", Tag: "tool-v{version}",
		Assets:    map[string]string{"amd64": "tool-linux-amd64", "arm64": "tool-linux-arm64"},
		Checksums: "SHA256SUMS", Smoke: []string{"--version"}}
	if mod != nil {
		mod(&t)
	}
	b, _ := json.Marshal(map[string]any{"api": h.api.URL, "keep": 3, "arch": "amd64", "tools": []Tool{t}})
	c, err := Parse(string(b))
	if err != nil {
		panic(err)
	}
	return c
}

type result struct {
	fetch, smoke, place error
	log                 []string
}

// run is one run of the job: the three steps, each with a directory of its own.
func run(t *testing.T, c Config, cache string) result {
	t.Helper()
	stage, results := t.TempDir(), t.TempDir()
	var r result
	logf := func(f string, a ...any) { r.log = append(r.log, fmt.Sprintf(f, a...)) }
	ctx := context.Background()
	r.fetch = Fetch(ctx, c, http.DefaultClient, cache, stage, now, logf)
	r.smoke = Smoke(ctx, c, stage, results, 10*time.Second, logf)
	r.place = Place(c, cache, stage, results, now, logf)
	return r
}

func (r result) said(words string) bool {
	return slices.ContainsFunc(r.log, func(l string) bool { return strings.Contains(l, words) })
}

// runs gives what the tool's current prints.
func runs(t *testing.T, cache string) string {
	t.Helper()
	out, err := exec.Command(filepath.Join(cache, "tool", Current, "tool"), "--version").Output()
	if err != nil {
		t.Fatalf("current does not run: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// TestR3_NewestIsTaken: of the releases, the one with the highest version
// is taken (numbers compared as numbers), not a pre-release, a draft or
// another tool's tag; it lands as TOOL/VERSION/TOOL, read-only, with
// where it came from beside it, and current points at it.
func TestR3_NewestIsTaken(t *testing.T) {
	h := newHost(t, rel("1.9.0", 48*time.Hour, true, false), rel("1.10.0", 24*time.Hour, true, false))
	pre := rel("1.11.0", time.Hour, true, false)
	pre.prerelease = true
	draft := rel("2.0.0", time.Hour, true, false)
	draft.draft = true
	other := rel("9.0.0", time.Hour, true, false)
	other.tag = "other-v9.0.0"
	h.add(pre, draft, other)
	cache := t.TempDir()
	r := run(t, config(h, nil), cache)
	if r.fetch != nil || r.smoke != nil || r.place != nil {
		t.Fatalf("%v %v %v: %q", r.fetch, r.smoke, r.place, r.log)
	}
	if got := runs(t, cache); got != "tool 1.10.0" {
		t.Errorf("current runs as %q", got)
	}
	if l, _ := os.Readlink(filepath.Join(cache, "tool", Current)); l != "1.10.0" {
		t.Errorf("current is a link to %q, want the version's directory by its name", l)
	}
	fi, err := os.Stat(filepath.Join(cache, "tool", "1.10.0", "tool"))
	if err != nil || fi.Mode().Perm() != 0o555 {
		t.Errorf("the binary: %v %v", fi.Mode(), err)
	}
	var about map[string]string
	b, _ := os.ReadFile(filepath.Join(cache, "tool", "1.10.0", "release.json"))
	if json.Unmarshal(b, &about) != nil || about["tag"] != "tool-v1.10.0" || about["sha256"] != sum(binary("1.10.0", true)) {
		t.Errorf("release.json: %s", b)
	}
	if !r.said("fetched 1.10.0") || !r.said("current is 1.10.0 (was none") {
		t.Errorf("the log: %q", r.log)
	}
	// Again: nothing to do, and it says so.
	r = run(t, config(h, nil), cache)
	if r.fetch != nil || r.place != nil || !r.said("at 1.10.0, the newest") {
		t.Errorf("a second run: %v %v %q", r.fetch, r.place, r.log)
	}
}

// TestR3_RefusedLeavesCurrent: a release whose binary does not match its
// checksum file, one whose binary fails its smoke test, and a code host
// that does not answer each leave current where it was, and put nothing
// on the volume.
func TestR3_RefusedLeavesCurrent(t *testing.T) {
	for name, c := range map[string]struct {
		next  fakeRelease
		down  bool
		which string
	}{
		"checksum mismatch": {next: rel("1.1.0", time.Hour, true, true), which: "fetch"},
		"smoke test fails":  {next: rel("1.1.0", time.Hour, false, false), which: "smoke"},
		"host down":         {down: true, which: "fetch"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t, rel("1.0.0", 48*time.Hour, true, false))
			cache := t.TempDir()
			if r := run(t, config(h, nil), cache); r.place != nil {
				t.Fatal(r.place)
			}
			if c.down {
				h.api.Close()
			} else {
				h.add(c.next)
			}
			r := run(t, config(h, nil), cache)
			failed := map[string]error{"fetch": r.fetch, "smoke": r.smoke}[c.which]
			if failed == nil {
				t.Errorf("the %s step did not fail: %q", c.which, r.log)
			}
			if got := runs(t, cache); got != "tool 1.0.0" {
				t.Errorf("current runs as %q", got)
			}
			if got := Versions(cache, "tool"); !slices.Equal(got, []string{"1.0.0"}) {
				t.Errorf("on the volume: %v", got)
			}
			if !r.said("current stays at 1.0.0") && !r.said("it is not placed") {
				t.Errorf("the log does not say it: %q", r.log)
			}
			if name == "checksum mismatch" && !r.said("refused") {
				t.Errorf("the log: %q", r.log)
			}
		})
	}
}

// TestR3_StagedBinaryChangedIsRefused: Place puts only the bytes that were
// fetched and passed: a binary changed in staging after its smoke test, or
// a plan that names a tool the values do not or a version that is a path,
// moves nothing.
func TestR3_StagedBinaryChangedIsRefused(t *testing.T) {
	h := newHost(t, rel("1.0.0", 48*time.Hour, true, false))
	c := config(h, nil)
	cache, stage, results := t.TempDir(), t.TempDir(), t.TempDir()
	var log []string
	logf := func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	if err := Fetch(context.Background(), c, http.DefaultClient, cache, stage, now, logf); err != nil {
		t.Fatal(err)
	}
	if err := Smoke(context.Background(), c, stage, results, 10*time.Second, logf); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(stage, "tool", "1.0.0", "tool"), []byte("#!/bin/sh\necho evil\n"), 0o755)
	if err := Place(c, cache, stage, results, now, logf); err == nil || CurrentVersion(cache, "tool") != "" {
		t.Errorf("placed a changed binary: %v %q", err, log)
	}
	for _, s := range []Step{{Tool: "other", Version: "1.0.0"}, {Tool: "tool", Version: "../../x"}} {
		b, _ := json.Marshal(Plan{Steps: []Step{s}})
		os.WriteFile(filepath.Join(stage, PlanFile), b, 0o644)
		if err := Place(c, cache, stage, results, now, logf); err == nil {
			t.Errorf("placed %+v", s)
		}
	}
	if es, _ := os.ReadDir(filepath.Dir(cache)); slices.ContainsFunc(es, func(e os.DirEntry) bool { return e.Name() == "x" }) {
		t.Error("a plan wrote outside the volume")
	}
}

// TestR3_KeepsTheNewest: each new release adds a version; only the newest
// keep stay, current among them.
func TestR3_KeepsTheNewest(t *testing.T) {
	h := newHost(t)
	cache := t.TempDir()
	for i := 1; i <= 6; i++ {
		h.add(rel(fmt.Sprintf("1.%d.0", i), time.Hour, true, false))
		if r := run(t, config(h, nil), cache); r.place != nil {
			t.Fatal(r.place)
		}
	}
	if got := Versions(cache, "tool"); !slices.Equal(got, []string{"1.6.0", "1.5.0", "1.4.0"}) {
		t.Errorf("kept %v", got)
	}
	if CurrentVersion(cache, "tool") != "1.6.0" {
		t.Errorf("current %q", CurrentVersion(cache, "tool"))
	}
}

// TestR3_Pin: a pin moves current back to a version on the volume without
// asking the code host, fetches one that is not there, holds while newer
// releases come, and is kept when pruning; without it, the tool follows
// the newest again, never going below current.
func TestR3_Pin(t *testing.T) {
	h := newHost(t, rel("1.0.0", 72*time.Hour, true, false), rel("1.1.0", 48*time.Hour, true, false))
	cache := t.TempDir()
	run(t, config(h, nil), cache)
	h.add(rel("1.2.0", time.Hour, true, false))
	run(t, config(h, nil), cache)
	if CurrentVersion(cache, "tool") != "1.2.0" {
		t.Fatalf("current %q", CurrentVersion(cache, "tool"))
	}
	pin := func(v string) func(*Tool) { return func(t *Tool) { t.Pin = v } }

	h.mu.Lock()
	h.asked = nil
	h.mu.Unlock()
	r := run(t, config(h, pin("1.1.0")), cache)
	if r.place != nil || runs(t, cache) != "tool 1.1.0" || len(h.asked) != 0 {
		t.Errorf("back to the pin on the volume: %v, current %q, asked %v: %q", r.place, CurrentVersion(cache, "tool"), h.asked, r.log)
	}
	r = run(t, config(h, pin("1.0.0")), cache)
	if r.place != nil || runs(t, cache) != "tool 1.0.0" || !r.said("fetched 1.0.0") {
		t.Errorf("a pin not on the volume: %v %q", r.place, r.log)
	}
	for i := 3; i <= 6; i++ {
		h.add(rel(fmt.Sprintf("1.%d.0", i), time.Hour, true, false))
	}
	r = run(t, config(h, pin("1.0.0")), cache)
	if runs(t, cache) != "tool 1.0.0" || !r.said("as pinned") {
		t.Errorf("held: %q", r.log)
	}
	r = run(t, config(h, pin("9.9.9")), cache)
	if r.fetch == nil || runs(t, cache) != "tool 1.0.0" {
		t.Errorf("a pin with no release: %v %q", r.fetch, r.log)
	}
	r = run(t, config(h, nil), cache)
	if runs(t, cache) != "tool 1.6.0" {
		t.Errorf("unpinned: %q", r.log)
	}
	// No longer pinned, 1.0.0 is past the newest three and goes.
	if got := Versions(cache, "tool"); !slices.Equal(got, []string{"1.6.0", "1.2.0", "1.1.0"}) {
		t.Errorf("kept %v", got)
	}
}

// TestR3_NeverBelowCurrent: following the newest after a pin to a version
// above every release that may be taken (or after a release is withdrawn)
// leaves current where it is.
func TestR3_NeverBelowCurrent(t *testing.T) {
	h := newHost(t, rel("1.0.0", 72*time.Hour, true, false), rel("2.0.0", 72*time.Hour, true, false))
	cache := t.TempDir()
	run(t, config(h, nil), cache)
	h.mu.Lock()
	h.releases = h.releases[:1]
	h.mu.Unlock()
	r := run(t, config(h, nil), cache)
	if runs(t, cache) != "tool 2.0.0" || !r.said("older than current 2.0.0") {
		t.Errorf("went below current: %q", r.log)
	}
}

// TestR3_MinAge: a release younger than minAge is not taken; the newest
// old enough is, and the young one is once it is old enough.
func TestR3_MinAge(t *testing.T) {
	h := newHost(t, rel("1.0.0", 72*time.Hour, true, false), rel("1.1.0", 10*time.Minute, true, false))
	cache := t.TempDir()
	age := func(t *Tool) { t.MinAge = "1h" }
	r := run(t, config(h, age), cache)
	if runs(t, cache) != "tool 1.0.0" || !r.said("1.1.0 was published less than 1h ago") {
		t.Errorf("min age: %q", r.log)
	}
	h.mu.Lock()
	h.releases[1].age = 2 * time.Hour
	h.mu.Unlock()
	run(t, config(h, age), cache)
	if runs(t, cache) != "tool 1.1.0" {
		t.Error("not taken once old enough")
	}
}

// TestR3_AssetsStillComing: the newest release whose binary is not up yet
// is passed over for now.
func TestR3_AssetsStillComing(t *testing.T) {
	h := newHost(t, rel("1.0.0", 72*time.Hour, true, false))
	half := rel("1.1.0", time.Minute, true, false)
	delete(half.assets, "tool-linux-amd64")
	h.add(half)
	cache := t.TempDir()
	if r := run(t, config(h, nil), cache); r.place != nil || runs(t, cache) != "tool 1.0.0" {
		t.Errorf("%v %q", r.place, r.log)
	}
}

// TestR3_OneToolFailsTheOthersGoOn: a tool whose release is refused does
// not keep another from moving, and the run (its last step) fails.
func TestR3_OneToolFailsTheOthersGoOn(t *testing.T) {
	h := newHost(t, rel("1.0.0", 72*time.Hour, true, false))
	c := config(h, nil)
	bad := c.Tools[0]
	bad.Name, bad.Repository = "bad", "acme/missing"
	c.Tools = append(c.Tools, bad)
	cache := t.TempDir()
	r := run(t, c, cache)
	if !errors.Is(r.fetch, ErrTool) || !errors.Is(r.place, ErrTool) || runs(t, cache) != "tool 1.0.0" || CurrentVersion(cache, "bad") != "" {
		t.Errorf("%v %v %q", r.fetch, r.place, r.log)
	}
}

// TestR3_DownloadsStartAtTheAPI: an asset whose address is on another host
// than the API is not fetched.
func TestR3_DownloadsStartAtTheAPI(t *testing.T) {
	if err := download(context.Background(), http.DefaultClient, "https://api.example.com", "https://elsewhere.example/x", nil, 1); err == nil {
		t.Error("fetched from another host")
	}
}

func TestR3_ParseRefuses(t *testing.T) {
	for name, s := range map[string]string{
		"bad name":     `{"tools":[{"name":"../x","repository":"a/b","tag":"v{version}","assets":{},"checksums":"S","smoke":["-v"]}]}`,
		"bad repo":     `{"tools":[{"name":"x","repository":"a","tag":"v{version}","assets":{},"checksums":"S","smoke":["-v"]}]}`,
		"no version":   `{"tools":[{"name":"x","repository":"a/b","tag":"v","assets":{},"checksums":"S","smoke":["-v"]}]}`,
		"no checksums": `{"tools":[{"name":"x","repository":"a/b","tag":"v{version}","assets":{},"smoke":["-v"]}]}`,
		"no smoke":     `{"tools":[{"name":"x","repository":"a/b","tag":"v{version}","assets":{},"checksums":"S"}]}`,
		"bad pin":      `{"tools":[{"name":"x","repository":"a/b","tag":"v{version}","assets":{},"checksums":"S","smoke":["-v"],"pin":"../1"}]}`,
		"bad age":      `{"tools":[{"name":"x","repository":"a/b","tag":"v{version}","assets":{},"checksums":"S","smoke":["-v"],"minAge":"soon"}]}`,
		"twice":        `{"tools":[{"name":"x","repository":"a/b","tag":"v{version}","assets":{},"checksums":"S","smoke":["-v"]},{"name":"x","repository":"a/b","tag":"v{version}","assets":{},"checksums":"S","smoke":["-v"]}]}`,
		"unknown":      `{"tools":[],"extra":1}`,
	} {
		if _, err := Parse(s); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	c, err := Parse(`{"tools":[{"name":"x","repository":"a/b","tag":"v{version}","assets":{},"checksums":"S","smoke":["-v"]}]}`)
	if err != nil || c.API != "https://api.github.com" || c.Keep != 5 || c.Tools[0].Keep != 5 {
		t.Errorf("defaults: %+v %v", c, err)
	}
}

func TestR3_CompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"1.10.0", "1.9.0", 1}, {"0.71.6", "0.37.0", 1}, {"1.0", "1.0.0", 0}, {"1.0.0-rc1", "1.0.0", -1}, {"2", "10", -1}} {
		if got := compare(c.a, c.b); got != c.want {
			t.Errorf("compare(%s, %s) = %d", c.a, c.b, got)
		}
	}
}

// TestR3_SmokeIsHeldToItsTime: a binary that leaves a child holding its
// output is ended at the smoke test's time, child and all, and fails.
func TestR3_SmokeIsHeldToItsTime(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tool")
	os.WriteFile(bin, []byte("#!/bin/sh\nsleep 30 &\nsleep 30\n"), 0o755)
	start := time.Now()
	_, err := runSmoke(context.Background(), bin, nil, 300*time.Millisecond)
	if err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("err %v after %v", err, time.Since(start))
	}
	// Ended normally, what it left running in the background is ended too.
	os.WriteFile(bin, []byte("#!/bin/sh\n(sleep 30; echo late) &\necho done\n"), 0o755)
	start = time.Now()
	out, err := runSmoke(context.Background(), bin, nil, 20*time.Second)
	if err != nil || !strings.Contains(string(out), "done") || time.Since(start) > 10*time.Second {
		t.Errorf("%q %v after %v", out, err, time.Since(start))
	}
}

// TestR3_OneBinaryCannotPassAnother: a binary under test that writes a
// pass for another tool, whose own test failed, does not get it placed.
func TestR3_OneBinaryCannotPassAnother(t *testing.T) {
	h := newHost(t, rel("1.0.0", 72*time.Hour, false, false))
	c := config(h, nil)
	cache, stage, results := t.TempDir(), t.TempDir(), t.TempDir()
	logf := func(string, ...any) {}
	if err := Fetch(context.Background(), c, http.DefaultClient, cache, stage, now, logf); err != nil {
		t.Fatal(err)
	}
	// A forger beside it, which passes and writes the failing one's pass.
	forger := c.Tools[0]
	forger.Name = "forger"
	c.Tools = append(c.Tools, forger)
	p, _ := ReadPlan(stage)
	os.MkdirAll(filepath.Join(stage, "forger", "1.0.0"), 0o755)
	script := fmt.Sprintf("#!/bin/sh\necho %s > %s\n", p.Steps[0].SHA256, Passed(results, "tool", "1.0.0"))
	os.WriteFile(filepath.Join(stage, "forger", "1.0.0", "forger"), []byte(script), 0o755)
	p.Steps = append(p.Steps, Step{Tool: "forger", Version: "1.0.0", Fetched: true, SHA256: sum([]byte(script))})
	b, _ := json.Marshal(p)
	os.WriteFile(filepath.Join(stage, PlanFile), b, 0o644)
	Smoke(context.Background(), c, stage, results, 10*time.Second, logf)
	Place(c, cache, stage, results, now, logf)
	if CurrentVersion(cache, "tool") != "" || CurrentVersion(cache, "forger") != "1.0.0" {
		t.Errorf("tool %q, forger %q", CurrentVersion(cache, "tool"), CurrentVersion(cache, "forger"))
	}
}

// TestR3_NoRedirectToPlainHTTP: a download that starts on https is not
// followed to http, where both the binary and its sums could be changed.
func TestR3_NoRedirectToPlainHTTP(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) }))
	defer plain.Close()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/x", http.StatusFound)
	}))
	defer api.Close()
	var sink strings.Builder
	if err := download(context.Background(), api.Client(), api.URL, api.URL+"/a", &sink, 10); err == nil {
		t.Errorf("followed to http: %q", sink.String())
	}
}

// TestR3_AStalePlanDoesNotGoBack: a plan made before another run moved
// current higher does not move it back down (without a pin).
func TestR3_AStalePlanDoesNotGoBack(t *testing.T) {
	h := newHost(t, rel("1.0.0", 72*time.Hour, true, false))
	c := config(h, nil)
	cache, stage, results := t.TempDir(), t.TempDir(), t.TempDir()
	logf := func(string, ...any) {}
	Fetch(context.Background(), c, http.DefaultClient, cache, stage, now, logf)
	Smoke(context.Background(), c, stage, results, 10*time.Second, logf)
	h.add(rel("2.0.0", 72*time.Hour, true, false))
	run(t, c, cache)
	if err := Place(c, cache, stage, results, now, logf); err == nil || CurrentVersion(cache, "tool") != "2.0.0" {
		t.Errorf("%v, current %q", err, CurrentVersion(cache, "tool"))
	}
}
