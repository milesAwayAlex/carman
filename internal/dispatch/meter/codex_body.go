package meter

import (
	"io"
	"sync"
	"sync/atomic"
)

// A turn's body is not held by the meter: it is scanned as it passes, so
// that what it costs is a few bytes a turn whatever the turn's size (the
// hard-tier review of slice A5: a body held whole let one pod's large
// turns take the meter, and the first provider's traffic with it, out of
// its memory). The model is read from the body's head before anything is
// sent (Codex writes it first); the rest is scanned on its way to the
// backend, and a body found to be what the meter does not pass (a second
// model, a second object, more than codexMostTurn) is cut before its end,
// so that the backend has no whole request to answer.

const (
	// codexMostTurn is the largest turn's body the meter passes.
	codexMostTurn = 64 << 20
	// codexMostHead is how far into a body its model must be named.
	codexMostHead = 1 << 20
	// codexMostModel is the longest model's name read.
	codexMostModel = 128
)

// codexScan follows a body's JSON as it passes, byte by byte, holding no
// more of it than a key's first bytes and the model's name: whether it is
// one object, the keys of its top level, and the value of "model".
type codexScan struct {
	n        int64
	depth    int
	started  bool
	done     bool // the top-level object closed
	inStr    bool
	esc      bool
	keyNext  bool // at the top level, the next string is a key
	inKey    bool
	key      [8]byte
	keyLen   int
	want     bool // the value after the key "model" comes next
	inModel  bool
	model    []byte
	named    int
	hasModel bool
	err      error
}

func (s *codexScan) fail(why string) {
	if s.err == nil {
		s.err = codexError(why)
	}
}

// feed scans b; after it, s.err says whether the body is still one the
// meter passes.
func (s *codexScan) feed(b []byte) {
	for _, c := range b {
		if s.err != nil {
			return
		}
		s.n++
		if s.n > codexMostTurn {
			s.fail(string(errTooLarge))
			return
		}
		if s.inStr {
			switch {
			case s.esc:
				s.esc = false
				if s.inModel {
					s.fail("the model's name has an escape in it")
				}
			case c == '\\':
				s.esc = true
				if s.inKey {
					// It may spell "model" another way: Codex writes its
					// keys plain, and the backend reads them unescaped.
					s.fail("the request has a key with an escape in it")
				}
			case c == '"':
				s.inStr = false
				if s.inKey {
					s.inKey = false
					if s.keyLen == 5 && string(s.key[:5]) == "model" {
						s.named++
						if s.named > 1 {
							s.fail("the request names its model twice")
							return
						}
						s.want = true
					}
				} else if s.inModel {
					s.inModel, s.hasModel = false, true
				}
			default:
				if s.inKey {
					if s.keyLen < len(s.key) {
						s.key[s.keyLen] = c
					}
					s.keyLen++
				} else if s.inModel {
					if len(s.model) >= codexMostModel {
						s.fail("the model's name is too long")
						return
					}
					s.model = append(s.model, c)
				}
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		if s.done {
			s.fail("the request has more than one JSON value")
			return
		}
		if !s.started {
			if c != '{' {
				s.fail("the request is not a JSON object")
				return
			}
			s.started, s.depth, s.keyNext = true, 1, true
			continue
		}
		if s.want && s.depth == 1 && c != ':' {
			s.want = false
			if c != '"' {
				s.fail("the request's model is not a string")
				return
			}
			s.inStr, s.inModel = true, true
			continue
		}
		switch c {
		case '"':
			s.inStr = true
			if s.depth == 1 && s.keyNext {
				s.inKey, s.keyNext, s.keyLen = true, false, 0
			}
		case '{', '[':
			s.depth++
		case '}', ']':
			s.depth--
			if s.depth == 0 {
				s.done = true
			}
		case ',':
			if s.depth == 1 {
				s.keyNext = true
			}
		}
	}
}

// end says whether what was scanned is a whole body the meter passes.
func (s *codexScan) end() error {
	if s.err != nil {
		return s.err
	}
	if !s.done || s.named != 1 || !s.hasModel || len(s.model) == 0 {
		return errNoModel
	}
	return nil
}

// codexBody is a turn's body on its way to the backend: the head already
// read and scanned, then the rest, scanned as it is read. A body the scan
// refuses ends there with the scan's error, and the bytes that showed it
// are not passed.
type codexBody struct {
	head []byte
	rest io.ReadCloser
	scan *codexScan
	sent atomic.Int64
	bad  atomic.Value // error: why the body was cut
	free func()       // gives back the room the head took
	once sync.Once
}

func (b *codexBody) Read(p []byte) (int, error) {
	if len(b.head) > 0 {
		n := copy(p, b.head)
		b.head = b.head[n:]
		b.sent.Add(int64(n))
		if len(b.head) == 0 {
			b.head = nil
			b.once.Do(b.free)
		}
		return n, nil
	}
	b.once.Do(b.free)
	if b.rest == nil {
		return 0, io.EOF
	}
	n, err := b.rest.Read(p)
	if n > 0 {
		b.scan.feed(p[:n])
		if b.scan.err != nil {
			b.bad.Store(b.scan.err)
			return 0, b.scan.err
		}
		b.sent.Add(int64(n))
	}
	if err == io.EOF {
		if e := b.scan.end(); e != nil {
			b.bad.Store(e)
			return n, e
		}
	}
	return n, err
}

func (b *codexBody) Close() error {
	b.once.Do(b.free)
	if b.rest == nil {
		return nil
	}
	return b.rest.Close()
}

// cut is why the body was cut on its way, or nil.
func (b *codexBody) cut() error {
	if e, ok := b.bad.Load().(error); ok {
		return e
	}
	return nil
}

// codexHeld is the room the heads of turns being read take, over all of
// them, and the most they may.
type codexHeld struct {
	Most int64
	now  atomic.Int64
}

func (h *codexHeld) take(n int64) bool {
	if h == nil {
		return true
	}
	most := h.Most
	if most <= 0 {
		most = 64 << 20
	}
	if h.now.Add(n) > most {
		h.now.Add(-n)
		return false
	}
	return true
}

func (h *codexHeld) give(n int64) {
	if h != nil {
		h.now.Add(-n)
	}
}

const (
	errNoModel  = codexError("the request is not a JSON object that names its model once")
	errTooLarge = codexError("the request is larger than the meter passes (64 MiB)")
	errNoRoom   = codexError("the egress proxy is reading as many requests as it holds room for")
)

// codexTurnBody reads a turn's head until its model is named and gives
// the body to pass on: the model, and the body whose rest is scanned as it
// goes. errNoRoom where the heads read together would take more room than
// held allows (asked again later), another error where the head shows the
// body is not one the meter passes.
func codexTurnBody(r io.ReadCloser, held *codexHeld) (string, *codexBody, error) {
	s := &codexScan{}
	var head []byte
	took := int64(0)
	free := func() { held.give(took) }
	const chunk = 16 << 10
	if !held.take(chunk) {
		return "", nil, errNoRoom
	}
	took = chunk
	buf := make([]byte, chunk)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.feed(buf[:n])
			if s.err != nil {
				free()
				return "", nil, s.err
			}
			if !held.take(int64(n)) {
				free()
				return "", nil, errNoRoom
			}
			took += int64(n)
			head = append(head, buf[:n]...)
		}
		if err == io.EOF {
			if e := s.end(); e != nil {
				free()
				return "", nil, e
			}
			_ = r.Close()
			r = nil
			break
		}
		if err != nil {
			free()
			return "", nil, err
		}
		if s.hasModel && !s.inModel {
			break
		}
		if len(head) > codexMostHead {
			free()
			return "", nil, codexError("the request does not name its model in its first MiB")
		}
	}
	return string(s.model), &codexBody{head: head, rest: r, scan: s, free: free}, nil
}
