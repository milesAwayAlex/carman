package disk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"carman/internal/dispatch/kube"
)

// inodeReader gives one node whose kubelet filesystem has free bytes and a
// share of its inodes free.
type inodeReader struct {
	free  uint64
	share float64 // percent of inodes free; 0: not counted
	err   error
	part  bool
}

func (r *inodeReader) Read(context.Context) ([]Reading, error) {
	f := FS{Name: "node", Available: r.free, Capacity: 200 * gib}
	if r.share > 0 {
		f.Inodes, f.InodesFree = 1_000_000, uint64(r.share*10_000)
	}
	rd := Reading{Node: "n1", FS: []FS{f}}
	if r.part {
		rd.Missing = []string{"image"}
		return []Reading{rd}, missingError{rd.Missing}
	}
	return []Reading{rd}, r.err
}

func held(t *testing.T, log *fakeLog, i int) Held {
	t.Helper()
	hs := log.of(TypeHeld)
	if len(hs) <= i {
		t.Fatalf("disk.held %d times, want at least %d", len(hs), i+1)
	}
	var h Held
	if err := json.Unmarshal(hs[i].Data, &h); err != nil {
		t.Fatal(err)
	}
	return h
}

// TestDiskAdmission_HeldUnderTheLineReleasedAboveItsMargin: free space
// under AdmitBelow holds new sessions (disk.held, once); it is released
// (disk.released) only once free space is back above the line by its
// margin (a tenth of it, a GiB at least), and held again if it falls.
func TestDiskAdmission_HeldUnderTheLineReleasedAboveItsMargin(t *testing.T) {
	log := &fakeLog{}
	r := &inodeReader{}
	gate := &Gate{}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 25 * gib, Gate: gate}
	for i, s := range []struct {
		free         uint64
		held         bool
		holds, frees int
	}{
		{40 * gib, false, 0, 0}, {26 * gib, false, 0, 0}, {24 * gib, true, 1, 0}, {20 * gib, true, 1, 0},
		{26 * gib, true, 1, 0}, // above the line, within its margin (27.5 GiB): still held
		{28 * gib, false, 1, 1}, {26 * gib, false, 1, 1}, {24 * gib, true, 2, 1},
	} {
		r.free = s.free
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		h, ok := gate.Held()
		if ok != s.held || len(log.of(TypeHeld)) != s.holds || len(log.of(TypeReleased)) != s.frees {
			t.Fatalf("step %d (%d GiB): held %v, %d disk.held, %d disk.released; want %v, %d, %d", i, s.free/gib, ok,
				len(log.of(TypeHeld)), len(log.of(TypeReleased)), s.held, s.holds, s.frees)
		}
		if ok && (h.Below != 25*gib || h.Above != 25*gib+Margin(25*gib) || h.Now != s.free) {
			t.Fatalf("step %d: the hold %+v", i, h)
		}
	}
	h, _ := gate.Held()
	words := h.Words()
	for _, want := range []string{"for disk: ", "under 25.0 GiB (dispatcher.disk.admitBelow)", "24.0 GiB free at the last reading", "back above 27.5 GiB free"} {
		if !strings.Contains(words, want) {
			t.Errorf("the words %q lack %q", words, want)
		}
	}
}

// TestDiskAdmission_TheHoldIsToldWithTheLowOfItsReading: a hold that
// begins with a crossing of a line is told by that crossing's notice
// (node.disk.low says Holds, disk.held names it); one that begins at
// a line the watch does not tell is told on its own.
func TestDiskAdmission_TheHoldIsToldWithTheLowOfItsReading(t *testing.T) {
	log := &fakeLog{}
	r := &inodeReader{free: 24 * gib}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 25 * gib}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var low Low
	json.Unmarshal(log.of(TypeLow)[0].Data, &low)
	if h := held(t, log, 0); h.Low != log.of(TypeLow)[0].ID || !low.Holds || low.HoldAbove != "27.5 GiB free" {
		t.Errorf("held with its low: %+v, %+v", h, low)
	}

	log = &fakeLog{}
	r.free = 28 * gib
	w = &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 30 * gib}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h := held(t, log, 0); h.Low != "" || len(log.of(TypeLow)) != 0 {
		t.Errorf("a hold at a line not told: %+v, %d low", h, len(log.of(TypeLow)))
	}
}

// TestDiskAdmission_InodesAreToldAndHeldAtTheLinesAsShares: the inodes a
// kubelet counts are told at the same lines taken as shares of the
// filesystem's size (25Gi of 200Gi: 12.5%), once per crossing, and hold
// new sessions as free space does.
func TestDiskAdmission_InodesAreToldAndHeldAtTheLinesAsShares(t *testing.T) {
	log := &fakeLog{}
	r := &inodeReader{free: 100 * gib, share: 50}
	gate := &Gate{}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 25 * gib, Gate: gate}
	pass := func() {
		t.Helper()
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	r.share = 12
	pass()
	lows := log.of(TypeLow)
	if len(lows) != 1 {
		t.Fatalf("%d low events at 12%% of inodes free, want 1", len(lows))
	}
	var low Low
	json.Unmarshal(lows[0].Data, &low)
	if low.Inodes == nil || low.Inodes.Share != 12 || low.Inodes.Line != 12.5 || low.Below != 25*gib || low.Free != 100*gib || !low.Holds {
		t.Errorf("the inodes' crossing: %+v %+v", low, low.Inodes)
	}
	if !strings.Contains(lows[0].ID, "/inodes/") {
		t.Errorf("its ID %q is not apart from the bytes'", lows[0].ID)
	}
	h, ok := gate.Held()
	if !ok || h.Inodes == nil || !h.NowInodes || h.NowShare != 12 {
		t.Fatalf("held for inodes: %v %+v", ok, h)
	}
	if words := h.Words(); !strings.Contains(words, "free inodes are under 12.5%") || !strings.Contains(words, "13.8% of its inodes free") {
		t.Errorf("the words: %q", words)
	}
	r.share = 13.5 // above the line, within its margin (13.75%)
	pass()
	if _, ok := gate.Held(); !ok || len(log.of(TypeRecovered)) != 0 {
		t.Errorf("within the margin: held %v, %d recovered", ok, len(log.of(TypeRecovered)))
	}
	r.share = 14
	pass()
	if _, ok := gate.Held(); ok || len(log.of(TypeRecovered)) != 1 || len(log.of(TypeReleased)) != 1 {
		t.Errorf("above the margin: held %v, %d recovered, %d released", ok, len(log.of(TypeRecovered)), len(log.of(TypeReleased)))
	}
	r.share = 7
	pass()
	if n := len(log.of(TypeLow)); n != 2 {
		t.Errorf("under the lower line from above both: %d low events, want 2", n)
	}
	r.share = 0 // a filesystem whose inodes are not counted: no crossing of them
	r.free = 100 * gib
	pass()
	if n := len(log.of(TypeLow)); n != 2 {
		t.Errorf("inodes not counted: %d low events", n)
	}
}

// TestDiskAdmission_AHoldOutlivesARestartAndABlindWatch: the hold is kept
// in the mark, so a restarted dispatcher holds from its first pass even
// when it cannot read; a pass that cannot read, or reads only part of a
// node, releases nothing; a whole reading with room does.
func TestDiskAdmission_AHoldOutlivesARestartAndABlindWatch(t *testing.T) {
	log := &fakeLog{}
	r := &inodeReader{free: 10 * gib}
	lines := []uint64{25 * gib}
	if err := (&Watch{Log: log, Reader: r, Below: lines, AdmitBelow: 25 * gib}).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	gate := &Gate{}
	w := &Watch{Log: log, Reader: r, Below: lines, AdmitBelow: 25 * gib, Gate: gate}
	r.free, r.err = 0, errors.New("dial tcp: connection refused")
	r.free = 100 * gib
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := gate.Held(); !ok || len(log.of(TypeReleased)) != 0 {
		t.Fatalf("a restarted watch that cannot read: held %v, %d released", ok, len(log.of(TypeReleased)))
	}
	r.err, r.part = nil, true
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := gate.Held(); !ok {
		t.Fatal("released by a partial reading")
	}
	r.part = false
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := gate.Held(); ok || len(log.of(TypeHeld)) != 1 || len(log.of(TypeReleased)) != 1 {
		t.Fatalf("a whole reading with room: held %v, %d held, %d released", ok, len(log.of(TypeHeld)), len(log.of(TypeReleased)))
	}
	var rel Released
	json.Unmarshal(log.of(TypeReleased)[0].Data, &rel)
	if rel.Free != 100*gib || rel.Off || rel.Since.IsZero() {
		t.Errorf("released: %+v", rel)
	}
}

// TestDiskAdmission_AHoldSwitchedOffIsReleased: with no line to hold at
// (dispatcher.disk.admitBelow unset), a hold the mark keeps is released,
// said to be switched off; and a pass that stopped before its mark
// records the same hold again under the same ID.
func TestDiskAdmission_AHoldSwitchedOffIsReleased(t *testing.T) {
	log := &fakeLog{}
	r := &inodeReader{free: 10 * gib}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib}, AdmitBelow: 25 * gib}
	before := log.mark
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	log.mark = before
	if err := w.Pass(context.Background()); err != nil || len(log.of(TypeHeld)) != 1 {
		t.Fatalf("again after a lost mark: %v, %d held", err, len(log.of(TypeHeld)))
	}
	gate := &Gate{}
	off := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib}, Gate: gate}
	if err := off.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var rel Released
	if rs := log.of(TypeReleased); len(rs) != 1 || json.Unmarshal(rs[0].Data, &rel) != nil || !rel.Off {
		t.Fatalf("switched off: %+v", log.of(TypeReleased))
	}
	if _, ok := gate.Held(); ok {
		t.Error("held with no line")
	}
}

// TestDiskAdmission_TheKubeletsInodesAreRead: the summary's inodesFree and
// inodes of each filesystem are read; a filesystem without them counts
// none.
func TestDiskAdmission_TheKubeletsInodesAreRead(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			u, _ := url.Parse("https://" + r.Host)
			fmt.Fprintf(w, `{"items":[{"metadata":{"name":"node-a"},"status":{"addresses":[{"type":"InternalIP","address":%q}],"daemonEndpoints":{"kubeletEndpoint":{"Port":%s}}}}]}`, u.Hostname(), u.Port())
		case "/stats/summary":
			fmt.Fprint(w, `{"node":{"fs":{"availableBytes":10,"capacityBytes":100,"inodesFree":3000000,"inodes":12580000},"runtime":{"imageFs":{"availableBytes":10,"capacityBytes":100}}}}`)
		}
	}))
	defer srv.Close()
	got, err := Kubelet{Client: &kube.Client{Base: srv.URL, HTTP: srv.Client()}}.Read(context.Background())
	if err != nil || len(got) != 1 || len(got[0].FS) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if f := got[0].FS[0]; f.InodesFree != 3_000_000 || f.Inodes != 12_580_000 {
		t.Errorf("the node's filesystem: %+v", f)
	}
	if f := got[0].FS[1]; f.Inodes != 0 {
		t.Errorf("the image filesystem has no inodes said: %+v", f)
	}
	if f, ok := got[0].LowestInodes(); !ok || f.Name != "node" {
		t.Errorf("the lowest of the inodes: %+v %v", f, ok)
	}
}

// TestDiskAdmission_TheGateHoldsFromTheMarkBeforeAPassEnds: a restarted
// watch whose pass fails after reading its mark (the log refusing its
// events) holds all the same.
func TestDiskAdmission_TheGateHoldsFromTheMarkBeforeAPassEnds(t *testing.T) {
	log := &fakeLog{}
	r := &inodeReader{free: 10 * gib}
	if err := (&Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, AdmitBelow: 25 * gib}).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	gate := &Gate{}
	r.free = 5 * gib
	log.fail = true
	if err := (&Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib, 8 * gib}, AdmitBelow: 25 * gib, Gate: gate}).Pass(context.Background()); err == nil {
		t.Fatal("a pass whose events could not be recorded says nothing")
	}
	if _, ok := gate.Held(); !ok {
		t.Error("not held after a failed pass, with a hold in the mark")
	}
}
