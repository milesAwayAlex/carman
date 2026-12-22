// Package toolcache keeps command-line tools that are released as binaries
// on a code host current on a volume agents' pods mount read-only (ADR
// 0123). A run has three steps, each in a container of its own:
//
//   - Fetch reads the volume, asks the code host's releases API which
//     version each tool should be at, and downloads what is missing to a
//     staging directory, checked against the checksum file of the same
//     release. It writes the plan there.
//   - Smoke runs each staged binary with the tool's smoke test, where the
//     staging directory and the volume are not writable.
//   - Place, the only step that writes the volume, puts each staged binary
//     that passed as TOOL/VERSION/TOOL, points TOOL/current at the version
//     the plan names (an atomic rename) and keeps the newest Keep versions.
//
// A tool's step that fails leaves its current as it was; the others go on.
package toolcache

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Current is the name of the link to a tool's version in use.
const Current = "current"

// PlanFile is the plan's name in the staging directory.
const PlanFile = "plan.json"

// Most a download may be, so that a wrong answer cannot fill the volume.
const (
	maxAsset     = 1 << 30
	maxChecksums = 1 << 20
	maxListing   = 32 << 20
	// The pages of releases read when the first has none that may be
	// taken (a repository that also releases other series).
	maxPages = 10
	// What one tool's fetch may take at most; the run's FetchSeconds,
	// shared among its tools, may give less.
	toolTimeout = 5 * time.Minute
	// The staging directory's default room: the job's emptyDir's size.
	defaultStage = 2 << 30
)

// Reserved are the names a tool may not take: the platform's own commands
// in agents' images and the shell and harness they run by, which a
// wrapper first on PATH would put a downloaded binary in place of. The
// chart refuses them too (toolCache.names).
var Reserved = []string{"agent-attach", "agent-definition", "agent-env", "agent-open", "agent-resume", "agent-session",
	"agent-share", "agent-tool", "agent-view", "agent-wake", "backup-state", "bash", "child-harness", "claude", "cmem",
	"codex", "codex-check", "harness-vet", "codex-credential", "codex-fetch", "dispatcher", "env", "node", "notify-owner", "oauth-credential", "renew-credential", "run-routine", "session-tier", "sh",
	"usage-reading", "warm-harness"}

// Tool is one tool as the values name it.
type Tool struct {
	// Name is the command's name on agents' PATH and the binary's on the volume.
	Name string `json:"name"`
	// Repository is OWNER/NAME on the code host.
	Repository string `json:"repository"`
	// Tag is a release's tag, with {version} where its version is.
	Tag string `json:"tag"`
	// Assets names the binary's asset for each architecture (Go's names:
	// amd64, arm64), with {version} where the version is.
	Assets map[string]string `json:"assets"`
	// Checksums is the release's checksum file (sha256sum's format).
	Checksums string `json:"checksums"`
	// Smoke is what the new binary is run with; it must end with status 0.
	Smoke []string `json:"smoke"`
	// MinAge: a release published less than this long ago is not taken yet.
	MinAge string `json:"minAge,omitempty"`
	// Pin holds the tool at this version instead of following the newest.
	Pin string `json:"pin,omitempty"`
	// Keep is how many versions stay on the volume; 0 is the config's.
	Keep int `json:"keep,omitempty"`
	// Skip names versions never taken (a bad release); current at one of
	// them may go down to the newest that is not.
	Skip []string `json:"skip,omitempty"`
}

// Config is the job's TOOL_CACHE variable.
type Config struct {
	// API is the code host's releases API (GitHub's, or one that answers as it does).
	API   string `json:"api"`
	Keep  int    `json:"keep"`
	Tools []Tool `json:"tools"`
	// Arch is the architecture whose assets are taken; the machine's when empty.
	Arch string `json:"arch,omitempty"`
	// StageBytes is the staging directory's room, which a run's downloads
	// together do not pass (the job's emptyDir is evicted past it).
	StageBytes int64 `json:"stageBytes,omitempty"`
	// FetchSeconds is what the fetch of all tools may take together (half
	// the job's deadline), shared among them, so that stalled answers
	// leave the smoke tests and the placing their time.
	FetchSeconds int `json:"fetchSeconds,omitempty"`
}

var (
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	repoRe    = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	versionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.-]+)?$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Parse reads and checks the configuration.
func Parse(s string) (Config, error) {
	var c Config
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("TOOL_CACHE: %w", err)
	}
	if c.API == "" {
		c.API = "https://api.github.com"
	}
	if c.Keep <= 0 {
		c.Keep = 5
	}
	if c.Arch == "" {
		c.Arch = runtime.GOARCH
	}
	if c.StageBytes <= 0 {
		c.StageBytes = defaultStage
	}
	if c.FetchSeconds <= 0 {
		c.FetchSeconds = 450
	}
	seen := map[string]bool{}
	for i, t := range c.Tools {
		switch {
		case !nameRe.MatchString(t.Name):
			return c, fmt.Errorf("tool %d: name %q is not a command's name", i, t.Name)
		case seen[t.Name]:
			return c, fmt.Errorf("tool %s is named twice", t.Name)
		case slices.Contains(Reserved, t.Name):
			return c, fmt.Errorf("tool %s: the name is the platform's own command's", t.Name)
		case !repoRe.MatchString(t.Repository) || slices.ContainsFunc(strings.Split(t.Repository, "/"), func(p string) bool { return p == "." || p == ".." }):
			return c, fmt.Errorf("tool %s: repository %q is not OWNER/NAME", t.Name, t.Repository)
		case strings.Count(t.Tag, "{version}") != 1:
			return c, fmt.Errorf("tool %s: tag %q has {version} once", t.Name, t.Tag)
		case t.Checksums == "":
			return c, fmt.Errorf("tool %s: no checksums file is named", t.Name)
		case len(t.Smoke) == 0:
			return c, fmt.Errorf("tool %s: no smoke test", t.Name)
		case t.Pin != "" && !versionRe.MatchString(t.Pin):
			return c, fmt.Errorf("tool %s: pin %q is not a version", t.Name, t.Pin)
		case t.Pin != "" && slices.Contains(t.Skip, t.Pin):
			return c, fmt.Errorf("tool %s: pinned to %s, which it skips", t.Name, t.Pin)
		}
		for _, v := range t.Skip {
			if !versionRe.MatchString(v) {
				return c, fmt.Errorf("tool %s: skip %q is not a version", t.Name, v)
			}
		}
		if _, err := t.minAge(); err != nil {
			return c, fmt.Errorf("tool %s: minAge: %w", t.Name, err)
		}
		seen[t.Name] = true
		if t.Keep <= 0 {
			c.Tools[i].Keep = c.Keep
		}
	}
	return c, nil
}

// toolTimeout is one tool's share of the fetch's time.
func (c Config) toolTimeout() time.Duration {
	return min(toolTimeout, time.Duration(c.FetchSeconds)*time.Second/time.Duration(max(len(c.Tools), 1)))
}

func (t Tool) minAge() (time.Duration, error) {
	if t.MinAge == "" {
		return 0, nil
	}
	return time.ParseDuration(t.MinAge)
}

func (c Config) tool(name string) (Tool, bool) {
	i := slices.IndexFunc(c.Tools, func(t Tool) bool { return t.Name == name })
	if i < 0 {
		return Tool{}, false
	}
	return c.Tools[i], true
}

// Step is what the plan says of one tool.
type Step struct {
	Tool    string `json:"tool"`
	Version string `json:"version"`
	// Fetched: the binary is staged, to be smoke-tested and placed.
	// Otherwise the version is on the volume already and current moves to it.
	Fetched bool   `json:"fetched"`
	SHA256  string `json:"sha256,omitempty"`
	Tag     string `json:"tag,omitempty"`
	Asset   string `json:"asset,omitempty"`
	From    string `json:"from,omitempty"`
	// size is what it takes of the staging directory.
	size int64
}

// Plan is what Fetch leaves for Place.
type Plan struct {
	Steps []Step `json:"steps"`
	// Failed names the tools Fetch could not do, so that Place fails too.
	Failed []string `json:"failed,omitempty"`
}

// ErrTool is in the error of a step that failed for some tools and did
// the others: the run goes on to the next step, which places those.
var ErrTool = errors.New("a tool failed")

// Logf is where a step says what it did, a line at a time.
type Logf func(format string, args ...any)

type release struct {
	Tag        string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Published  time.Time `json:"published_at"`
	Assets     []asset   `json:"assets"`
}

type asset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// CurrentVersion is the version a tool's current names, or "".
func CurrentVersion(cache, tool string) string {
	v, err := os.Readlink(filepath.Join(cache, tool, Current))
	if err != nil || !versionRe.MatchString(v) {
		return ""
	}
	return v
}

func present(cache, tool, version string) bool {
	fi, err := os.Stat(filepath.Join(cache, tool, version, tool))
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

// About is what release.json beside a placed binary says of it.
type About struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Asset      string `json:"asset"`
	SHA256     string `json:"sha256"`
	Checksums  string `json:"checksums"`
	Placed     string `json:"placed"`
}

// AboutFile is the name of what is said of a placed binary, beside it.
const AboutFile = "release.json"

// source is the repository, tag and asset a version of the tool comes
// from as the values say now.
func (c Config) source(t Tool, version string) About {
	return About{Repository: t.Repository, Tag: strings.ReplaceAll(t.Tag, "{version}", version),
		Asset: strings.ReplaceAll(t.Assets[c.Arch], "{version}", version)}
}

// sameSource: the version on the volume came from where the values say
// it comes from now; one placed from another repository, tag or asset
// (the values changed since) is fetched again.
func sameSource(c Config, cache string, t Tool, version string) bool {
	b, err := os.ReadFile(filepath.Join(cache, t.Name, version, AboutFile))
	if err != nil {
		return false
	}
	var a About
	if json.Unmarshal(b, &a) != nil {
		return false
	}
	want := c.source(t, version)
	return strings.EqualFold(a.Repository, want.Repository) && a.Tag == want.Tag && a.Asset == want.Asset
}

// have: the version is on the volume, from where the values say.
func have(c Config, cache string, t Tool, version string) bool {
	return present(cache, t.Name, version) && sameSource(c, cache, t, version)
}

// Fetch decides each tool's version and stages what is missing, then
// writes the plan. It fails when any tool failed; the plan has the others.
func Fetch(ctx context.Context, c Config, client *http.Client, cache, stage string, now time.Time, logf Logf) error {
	var plan Plan
	staged := int64(0)
	for _, t := range c.Tools {
		tctx, cancel := context.WithTimeout(ctx, c.toolTimeout())
		s, err := fetchOne(tctx, c, t, client, cache, stage, c.StageBytes-staged, now, logf)
		cancel()
		if err != nil {
			logf("%s: %v; current stays at %s", t.Name, err, orNone(CurrentVersion(cache, t.Name)))
			plan.Failed = append(plan.Failed, t.Name)
			continue
		}
		if s != nil {
			plan.Steps = append(plan.Steps, *s)
			staged += s.size
		}
	}
	b, _ := json.MarshalIndent(plan, "", "  ")
	if err := os.WriteFile(filepath.Join(stage, PlanFile), b, 0o644); err != nil {
		return err
	}
	if plan.Failed != nil {
		return fmt.Errorf("%w: fetch failed for %s", ErrTool, strings.Join(plan.Failed, ", "))
	}
	return nil
}

func orNone(v string) string {
	if v == "" {
		return "none (the image's binary)"
	}
	return v
}

func fetchOne(ctx context.Context, c Config, t Tool, client *http.Client, cache, stage string, room int64, now time.Time, logf Logf) (*Step, error) {
	cur := CurrentVersion(cache, t.Name)
	// A pin that is on the volume needs nothing of the code host.
	if t.Pin != "" && have(c, cache, t, t.Pin) {
		if t.Pin == cur {
			logf("%s: at %s, as pinned", t.Name, cur)
			return nil, nil
		}
		logf("%s: pinned to %s, which is on the volume; current moves to it from %s", t.Name, t.Pin, orNone(cur))
		return &Step{Tool: t.Name, Version: t.Pin, From: cur}, nil
	}
	// A current that is skipped, or was placed from another source than
	// the values now name, does not hold the tool at or above it.
	free := cur != "" && (slices.Contains(t.Skip, cur) || !sameSource(c, cache, t, cur))
	if free && !slices.Contains(t.Skip, cur) {
		logf("%s: current %s came from another repository, tag or asset than the values now name; it is not kept", t.Name, cur)
	}
	rel, err := choose(ctx, c, t, client, cur, free, now, logf)
	if err != nil {
		return nil, err
	}
	if rel == nil {
		logf("%s: at %s, the newest that may be taken", t.Name, orNone(cur))
		return nil, nil
	}
	version := versionOf(t, rel.Tag)
	if version == cur && have(c, cache, t, cur) {
		logf("%s: at %s, %s", t.Name, cur, ternary(t.Pin != "", "as pinned", "the newest that may be taken"))
		return nil, nil
	}
	if have(c, cache, t, version) {
		logf("%s: %s is on the volume; current moves to it from %s", t.Name, version, orNone(cur))
		return &Step{Tool: t.Name, Version: version, From: cur}, nil
	}
	if present(cache, t.Name, version) {
		logf("%s: %s on the volume came from another repository, tag or asset than the values now name; it is fetched again", t.Name, version)
	}
	asset := strings.ReplaceAll(t.Assets[c.Arch], "{version}", version)
	sums := strings.ReplaceAll(t.Checksums, "{version}", version)
	assetURL, sumsURL := "", ""
	for _, a := range rel.Assets {
		switch a.Name {
		case asset:
			assetURL = a.URL
		case sums:
			sumsURL = a.URL
		}
	}
	if assetURL == "" || sumsURL == "" {
		return nil, fmt.Errorf("release %s has no asset %s or no %s", rel.Tag, asset, sums)
	}
	// Both from this repository's releases on the API's host: a listing
	// cannot send the download to another repository's assets.
	assets := strings.TrimRight(c.API, "/") + "/repos/" + t.Repository + "/releases/assets/"
	for _, u := range []string{assetURL, sumsURL} {
		if !under(assets, u) {
			return nil, fmt.Errorf("release %s: the asset's address %s is not under %s", rel.Tag, u, assets)
		}
	}
	if room -= maxChecksums; room <= 0 {
		return nil, fmt.Errorf("no room left in staging (toolCache.stageMiB) for %s", rel.Tag)
	}
	var list bytes.Buffer
	if err := download(ctx, client, c.API, sumsURL, &list, maxChecksums); err != nil {
		return nil, fmt.Errorf("%s of %s: %w", sums, rel.Tag, err)
	}
	want, err := checksumFor(list.Bytes(), asset)
	if err != nil {
		return nil, fmt.Errorf("%s of %s: %w", sums, rel.Tag, err)
	}
	dir := filepath.Join(stage, t.Name, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	bin := filepath.Join(dir, t.Name)
	f, err := os.OpenFile(bin, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	most := min(int64(maxAsset), room)
	err = download(ctx, client, c.API, assetURL, io.MultiWriter(f, h), most)
	if err != nil && most < maxAsset && errors.Is(err, errTooLarge) {
		err = fmt.Errorf("%w: it would pass the room left in staging (toolCache.stageMiB)", err)
	}
	size, _ := f.Seek(0, io.SeekCurrent)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	got := hex.EncodeToString(h.Sum(nil))
	if err == nil && got != want {
		err = fmt.Errorf("its sha256 is %s and %s says %s: refused", got, sums, want)
	}
	if err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("%s of %s: %w", asset, rel.Tag, err)
	}
	logf("%s: fetched %s (%s of %s, sha256 %s, matches %s)", t.Name, version, asset, rel.Tag, got, sums)
	return &Step{Tool: t.Name, Version: version, Fetched: true, SHA256: got, Tag: rel.Tag, Asset: asset, From: cur, size: size}, nil
}

func ternary(c bool, a, b string) string {
	if c {
		return a
	}
	return b
}

// tagRe is a pattern that matches the tool's tags and takes their version.
func tagRe(t Tool) *regexp.Regexp {
	before, after, _ := strings.Cut(t.Tag, "{version}")
	return regexp.MustCompile("^" + regexp.QuoteMeta(before) + `([0-9][0-9A-Za-z.+-]*)` + regexp.QuoteMeta(after) + "$")
}

func versionOf(t Tool, tag string) string {
	m := tagRe(t).FindStringSubmatch(tag)
	if m == nil || !versionRe.MatchString(m[1]) {
		return ""
	}
	return m[1]
}

// choose finds the release a tool should be at: the pinned one, or the
// newest that is published, not a pre-release, not skipped, old enough
// and has the asset and the checksum file, never older than current
// unless current is free (skipped, or from another source). Nil: stay where it is. Releases are read
// a page at a time, until a page has one that may be taken.
func choose(ctx context.Context, c Config, t Tool, client *http.Client, cur string, free bool, now time.Time, logf Logf) (*release, error) {
	if _, ok := t.Assets[c.Arch]; !ok {
		return nil, fmt.Errorf("no asset is named for %s", c.Arch)
	}
	base := strings.TrimRight(c.API, "/") + "/repos/" + t.Repository + "/releases"
	if t.Pin != "" {
		tag := strings.ReplaceAll(t.Tag, "{version}", t.Pin)
		var r release
		if err := getJSON(ctx, client, base+"/tags/"+url.PathEscape(tag), &r); err != nil {
			return nil, fmt.Errorf("pinned to %s: release %s: %w", t.Pin, tag, err)
		}
		if r.Tag != tag || r.Draft {
			return nil, fmt.Errorf("pinned to %s: no published release %s", t.Pin, tag)
		}
		return &r, nil
	}
	minAge, _ := t.minAge()
	pattern := t.Assets[c.Arch]
	var best *release
	bestV, young := "", ""
	for page := 1; page <= maxPages && best == nil; page++ {
		var rs []release
		if err := getJSON(ctx, client, fmt.Sprintf("%s?per_page=100&page=%d", base, page), &rs); err != nil {
			return nil, fmt.Errorf("releases of %s: %w", t.Repository, err)
		}
		for i := range rs {
			if r := &rs[i]; take(t, r, pattern, minAge, now, &young) && (best == nil || compare(versionOf(t, r.Tag), bestV) > 0) {
				best, bestV = r, versionOf(t, r.Tag)
			}
		}
		if len(rs) < 100 {
			break
		}
	}
	if young != "" && (best == nil || compare(young, bestV) > 0) {
		logf("%s: %s was published less than %s ago; not taken yet", t.Name, young, t.MinAge)
	}
	if best == nil {
		if cur == "" || free {
			return nil, fmt.Errorf("no release of %s matches %s with the asset %s and the checksum file", t.Repository, t.Tag, pattern)
		}
		return nil, nil
	}
	if cur != "" && compare(bestV, cur) < 0 {
		if free {
			logf("%s: current %s is skipped or from elsewhere; it goes down to %s", t.Name, cur, bestV)
			return best, nil
		}
		logf("%s: the newest that may be taken, %s, is older than current %s; current stays", t.Name, bestV, cur)
		return nil, nil
	}
	return best, nil
}

// take: the release may be taken, by its tag, state, age (young is the
// highest too young, said in the log) and assets.
func take(t Tool, r *release, pattern string, minAge time.Duration, now time.Time, young *string) bool {
	v := versionOf(t, r.Tag)
	if v == "" || r.Draft || r.Prerelease || slices.Contains(t.Skip, v) {
		return false
	}
	if now.Sub(r.Published) < minAge {
		if *young == "" || compare(v, *young) > 0 {
			*young = v
		}
		return false
	}
	// Its assets may still be on their way up.
	for _, name := range []string{pattern, t.Checksums} {
		name = strings.ReplaceAll(name, "{version}", v)
		if !slices.ContainsFunc(r.Assets, func(a asset) bool { return a.Name == name }) {
			return false
		}
	}
	return true
}

// compare orders versions: dotted numbers by number, and a version with a
// suffix (1.2.0-rc1) before the same without one.
func compare(a, b string) int {
	na, sa := splitVersion(a)
	nb, sb := splitVersion(b)
	for i := 0; i < max(len(na), len(nb)); i++ {
		var x, y int
		if i < len(na) {
			x = na[i]
		}
		if i < len(nb) {
			y = nb[i]
		}
		if x != y {
			return ternaryInt(x < y, -1, 1)
		}
	}
	switch {
	case sa == sb:
		return 0
	case sa == "":
		return 1
	case sb == "":
		return -1
	}
	return strings.Compare(sa, sb)
}

func ternaryInt(c bool, a, b int) int {
	if c {
		return a
	}
	return b
}

func splitVersion(v string) ([]int, string) {
	i := strings.IndexAny(v, "-+")
	suffix := ""
	if i >= 0 {
		v, suffix = v[:i], v[i:]
	}
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out, suffix
}

// checksumFor finds the asset's line in a sha256sum list.
func checksumFor(list []byte, asset string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(list))
	found := ""
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 || strings.TrimPrefix(f[1], "*") != asset {
			continue
		}
		sum := strings.ToLower(f[0])
		if !sha256Re.MatchString(sum) {
			return "", fmt.Errorf("the line for %s has no sha256", asset)
		}
		if found != "" && found != sum {
			return "", fmt.Errorf("two sums for %s", asset)
		}
		found = sum
	}
	if found == "" {
		return "", fmt.Errorf("no sum for %s", asset)
	}
	return found, nil
}

// sameHost: an address the API gave is on the API's host. Downloads start
// there (the host's redirect to its storage is followed by the client).
func sameHost(api, u string) bool {
	a, err1 := url.Parse(api)
	b, err2 := url.Parse(u)
	return err1 == nil && err2 == nil && a.Scheme == b.Scheme && a.Host == b.Host
}

// under: an address the API gave is on its host, below prefix (an
// address of the same form), with nothing that climbs out of it; the
// repository's part is compared without case, as the code host names
// repositories.
func under(prefix, u string) bool {
	p, err1 := url.Parse(prefix)
	b, err2 := url.Parse(u)
	if err1 != nil || err2 != nil || !sameHost(prefix, u) || b.User != nil || b.RawQuery != "" || b.Fragment != "" {
		return false
	}
	rest, ok := strings.CutPrefix(strings.ToLower(b.Path), strings.ToLower(p.Path))
	return ok && rest != "" && path.Clean(b.Path) == b.Path && !strings.Contains(b.EscapedPath(), "%2") && !strings.Contains(b.EscapedPath(), "%5")
}

func getJSON(ctx context.Context, client *http.Client, u string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "agent-tool-cache")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxListing))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}

func download(ctx context.Context, client *http.Client, api, u string, w io.Writer, most int64) error {
	if !sameHost(api, u) {
		return fmt.Errorf("the asset's address %s is not on %s", u, api)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", "agent-tool-cache")
	// The host's redirect to its storage is followed, never from https to http.
	guarded := *client
	guarded.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == "https" && r.URL.Scheme != "https" {
			return fmt.Errorf("redirected from https to %s", r.URL.Redacted())
		}
		return nil
	}
	resp, err := guarded.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, most+1))
	if err == nil && n > most {
		err = fmt.Errorf("%w: larger than %d bytes", errTooLarge, most)
	}
	return err
}

var errTooLarge = errors.New("too large")

// ReadPlan reads the plan Fetch left.
func ReadPlan(stage string) (Plan, error) {
	var p Plan
	b, err := os.ReadFile(filepath.Join(stage, PlanFile))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

// Passed is the file Smoke leaves for a binary that passed.
func Passed(results, tool, version string) string {
	return filepath.Join(results, tool+"@"+version)
}

// Smoke runs each staged binary with its tool's smoke test and leaves a
// file in results for each that passed. It fails when any failed.
func Smoke(ctx context.Context, c Config, stage, results string, timeout time.Duration, logf Logf) error {
	p, err := ReadPlan(stage)
	if err != nil {
		return err
	}
	// What a binary under test leaves running, even out of its process
	// group (setsid), stays this process's to end: it is not handed to
	// the container's first process.
	if err := becomeSubreaper(); err != nil {
		return fmt.Errorf("smoke: %w", err)
	}
	var failed []string
	passed := map[string]string{}
	for _, s := range p.Steps {
		t, ok := c.tool(s.Tool)
		if !s.Fetched || !ok || !versionRe.MatchString(s.Version) {
			continue
		}
		bin := filepath.Join(stage, t.Name, s.Version, t.Name)
		out, err := runSmoke(ctx, bin, t.Smoke, timeout)
		sweep()
		if err != nil {
			logf("%s: %s %s failed (%v): %s; it is not placed", t.Name, s.Version, strings.Join(t.Smoke, " "), err, tail(out))
			failed = append(failed, t.Name)
			continue
		}
		passed[Passed(results, t.Name, s.Version)] = s.SHA256
		logf("%s: %s %s passed: %s", t.Name, s.Version, strings.Join(t.Smoke, " "), tail(out))
	}
	// What a binary under test left in results is not taken: only what
	// passed is written, after every test and all it started have ended.
	sweep()
	if err := empty(results); err != nil {
		return err
	}
	for f, sum := range passed {
		if err := os.WriteFile(f, []byte(sum+"\n"), 0o644); err != nil {
			return err
		}
	}
	if failed != nil {
		return fmt.Errorf("%w: smoke test failed for %s", ErrTool, strings.Join(failed, ", "))
	}
	return nil
}

// empty removes everything in dir, making what a binary under test left
// there without rights (a directory of mode 000) removable first. What
// cannot be removed still fails the run: a file left there could pass
// for a result.
func empty(dir string) error {
	es, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range es {
		p := filepath.Join(dir, e.Name())
		if os.RemoveAll(p) == nil {
			continue
		}
		_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				_ = os.Chmod(q, 0o700)
			}
			return nil
		})
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}

// runSmoke runs a binary under test in a process group of its own, which
// is ended when it returns or its time is up. Its output goes to a file, so
// that a child it leaves holding it keeps nothing waiting; the first 64 KiB
// are kept.
func runSmoke(ctx context.Context, bin string, args []string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	f, err := os.CreateTemp("", "smoke-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	err = cmd.Wait()
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what it left running
	if ctx.Err() != nil {
		err = fmt.Errorf("not done in %s", timeout)
	}
	out := make([]byte, 64<<10)
	n, _ := f.ReadAt(out, 0)
	return out[:n], err
}

func tail(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 200 {
		s = s[len(s)-200:]
	}
	return s
}

// Place carries out the plan: puts what passed on the volume, moves
// current, and prunes. It fails when any tool's step failed.
func Place(c Config, cache, stage, results string, now time.Time, logf Logf) error {
	lock, err := os.OpenFile(filepath.Join(cache, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	p, err := ReadPlan(stage)
	if err != nil {
		return err
	}
	failed := slices.Clone(p.Failed)
	for _, s := range p.Steps {
		if err := placeOne(c, s, cache, stage, results, now, logf); err != nil {
			logf("%s: %v; current stays at %s", s.Tool, err, orNone(CurrentVersion(cache, s.Tool)))
			failed = append(failed, s.Tool)
		}
	}
	// Every tool is pruned, whether it moved or not: a lower keep takes
	// effect at the next run.
	for _, t := range c.Tools {
		prune(cache, t, t.Keep, logf)
	}
	if failed != nil {
		return fmt.Errorf("%w: not moved: %s", ErrTool, strings.Join(failed, ", "))
	}
	return nil
}

func placeOne(c Config, s Step, cache, stage, results string, now time.Time, logf Logf) error {
	t, ok := c.tool(s.Tool)
	if !ok {
		return fmt.Errorf("the plan names a tool the values do not")
	}
	if !versionRe.MatchString(s.Version) {
		return fmt.Errorf("the plan's version %q is not a version", s.Version)
	}
	// Another run may have moved current since this run's plan was made.
	if cur := CurrentVersion(cache, t.Name); t.Pin == "" && cur != "" && !slices.Contains(t.Skip, cur) && sameSource(c, cache, t, cur) && compare(s.Version, cur) < 0 {
		return fmt.Errorf("current is %s by now, and %s is older", cur, s.Version)
	}
	dir := filepath.Join(cache, t.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if s.Fetched {
		if err := put(t, s, cache, stage, results, now, logf); err != nil {
			return err
		}
	} else if !present(cache, t.Name, s.Version) {
		return fmt.Errorf("%s is not on the volume", s.Version)
	}
	if err := point(dir, s.Version); err != nil {
		return err
	}
	logf("%s: current is %s (was %s)", t.Name, s.Version, orNone(s.From))
	return nil
}

// put copies a staged binary that passed into TOOL/VERSION, whole or not at all.
func put(t Tool, s Step, cache, stage, results string, now time.Time, logf Logf) error {
	passed, err := os.ReadFile(Passed(results, t.Name, s.Version))
	if err != nil {
		return fmt.Errorf("%s did not pass its smoke test", s.Version)
	}
	if strings.TrimSpace(string(passed)) != s.SHA256 || !sha256Re.MatchString(s.SHA256) {
		return fmt.Errorf("%s: what passed is not what was fetched", s.Version)
	}
	src, err := os.Open(filepath.Join(stage, t.Name, s.Version, t.Name))
	if err != nil {
		return err
	}
	defer src.Close()
	// Room for it, now that it is to be placed: the volume holds keep
	// versions of each tool (and current and the pin), never keep and
	// one more.
	if !present(cache, t.Name, s.Version) {
		prune(cache, t, t.Keep-1, logf)
	}
	dir := filepath.Join(cache, t.Name)
	tmp, err := os.MkdirTemp(dir, ".incoming-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dst, err := os.OpenFile(filepath.Join(tmp, t.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, maxAsset+1))
	if err == nil {
		err = dst.Sync()
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != s.SHA256 {
		return fmt.Errorf("%s: the staged binary's sha256 is %s, fetched as %s: refused", s.Version, got, s.SHA256)
	}
	if err := os.Chmod(filepath.Join(tmp, t.Name), 0o555); err != nil {
		return err
	}
	// What it is and where it came from, for whoever reads the volume.
	about, _ := json.MarshalIndent(About{Repository: t.Repository, Tag: s.Tag, Asset: s.Asset, SHA256: s.SHA256,
		Checksums: strings.ReplaceAll(t.Checksums, "{version}", s.Version), Placed: now.UTC().Format(time.RFC3339)}, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, AboutFile), append(about, '\n'), 0o444); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	final := filepath.Join(dir, s.Version)
	if _, err := os.Lstat(final); err == nil {
		// The version is there from another source (Fetch fetched it again
		// for that): the new one takes its place in one step, where the
		// system can, so that a current that names it never dangles.
		if err := replace(tmp, final); err != nil {
			return fmt.Errorf("%s: %w", s.Version, err)
		}
		return syncDir(dir)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fmt.Errorf("%s: %w", s.Version, err)
	}
	return syncDir(dir)
}

// replace puts directory NEW in OLD's place: by an exchange where the
// system has one, the old then removed; else by moving the old aside
// first, which leaves OLD missing for that moment.
func replace(neu, old string) error {
	if err := exchange(neu, old); err == nil {
		return os.RemoveAll(neu)
	}
	aside := filepath.Join(filepath.Dir(old), fmt.Sprintf(".replaced-%d", os.Getpid()))
	os.RemoveAll(aside)
	if err := os.Rename(old, aside); err != nil {
		return err
	}
	if err := os.Rename(neu, old); err != nil {
		os.Rename(aside, old)
		return err
	}
	return os.RemoveAll(aside)
}

// point makes DIR/current name VERSION, by renaming a new link over it.
func point(dir, version string) error {
	tmp := filepath.Join(dir, fmt.Sprintf(".current-%d", os.Getpid()))
	os.Remove(tmp)
	if err := os.Symlink(version, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, Current)); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
		return err
	}
	return nil
}

// Versions lists the versions on the volume for a tool, newest first.
func Versions(cache, tool string) []string {
	es, _ := os.ReadDir(filepath.Join(cache, tool))
	var out []string
	for _, e := range es {
		if e.IsDir() && versionRe.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	slices.SortFunc(out, func(a, b string) int { return compare(b, a) })
	return out
}

// prune keeps the newest keep versions, and current and the pin whatever
// their age, and removes what a run that stopped half-way left.
func prune(cache string, t Tool, keep int, logf Logf) {
	dir := filepath.Join(cache, t.Name)
	cur := CurrentVersion(cache, t.Name)
	kept := 0
	for _, v := range Versions(cache, t.Name) {
		if kept < keep || v == cur || v == t.Pin {
			kept++
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, v)); err != nil {
			logf("%s: could not remove %s: %v", t.Name, v, err)
			continue
		}
		logf("%s: removed %s (keeps %d)", t.Name, v, t.Keep)
	}
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		if strings.HasPrefix(e.Name(), ".incoming-") || strings.HasPrefix(e.Name(), ".current-") || strings.HasPrefix(e.Name(), ".replaced-") {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}
