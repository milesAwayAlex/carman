package meter

import (
	"slices"
	"time"
)

// NoRoom is a stretch in which no account has room for a new session of a
// model: since when, and when the first account was to have room again
// (0 where not known). The owner is told of a rest or a line once in it
// (ADR new-account-rest-notice).
type NoRoom struct {
	Since time.Time `json:"since"`
	Until int64     `json:"until,omitempty"`
}

// mostRoom is how many accounts with room a rest names.
const mostRoom = 8

// judgeRoom says on a rest or a line of an account whether any account
// still has room for a new session of the model, by the bindings' rule
// (placeable), and, where none has, which has room again first and since
// when none has had: the first rest or line to find none opens the
// stretch, the ones after it in the stretch name its start.
func (b *Bindings) judgeRoom(w *Would, model string, now time.Time) {
	may, none := b.placeable(model, now)
	w.NoRoom = &none
	if !none {
		w.Room = may[:min(len(may), mostRoom)]
		// Room for the model is room for a session of any model too: an
		// account that has it neither rests nor is at a line of its own.
		for _, m := range []string{model, ""} {
			if _, open := b.noRoom[m]; open {
				delete(b.noRoom, m)
				b.changed = true
			}
		}
		return
	}
	w.RoomOn, w.RoomAt = b.firstRoom(model, now)
	if s, open := b.noRoomOf(model, now); open {
		since := s.Since
		w.NoRoomSince = &since
		return
	}
	// With no room for a session of any model, the stretch is every
	// model's: a rest of another model in it is not told again.
	key, until := model, w.RoomAt
	if _, noneAny := b.placeable("", now); noneAny && model != "" {
		key = ""
		_, until = b.firstRoom("", now)
	}
	if b.noRoom == nil {
		b.noRoom = map[string]NoRoom{}
	}
	if _, known := b.noRoom[key]; known || len(b.noRoom) <= mostModels {
		b.noRoom[key] = NoRoom{Since: now, Until: until}
		b.changed = true
	}
}

// noRoomOf is the stretch with no room a new session of the model is in:
// its own, or that of a session of any model, which no account has room
// for only where none has for any model.
func (b *Bindings) noRoomOf(model string, now time.Time) (NoRoom, bool) {
	for _, m := range []string{model, ""} {
		if s, ok := b.noRoom[m]; ok && (s.Until == 0 || s.Until > now.Unix()) {
			return s, true
		}
	}
	return NoRoom{}, false
}

// firstRoom is the account that has room again first for a new session of
// the model, where none has now, and when: each account's latest rest for
// the model, and the reset of each window its last reading shows at its
// line (the five-hour one at the ceiling, the week at Full, the model's
// own at OwnFull). An account with a line whose reset is not known is
// not counted; with none counted, nothing.
func (b *Bindings) firstRoom(model string, now time.Time) (string, int64) {
	first, when := "", int64(0)
	for _, n := range b.candidates("", "", model, "", now) {
		_, at := b.resting(n, model, now)
		s := b.stand[n]
		if s != nil && !s.At.IsZero() {
			st := brought(s.Stood, now)
			var ends []int64
			if s.FiveHourWindow && st.FiveHour.Utilization >= orDefault(b.Ceiling, 0.85) {
				ends = append(ends, st.FiveHour.ResetsAt)
			}
			if st.SevenDay.Utilization >= orDefault(b.Full, 0.98) {
				ends = append(ends, st.SevenDay.ResetsAt)
			}
			if w, ok := s.Own[model]; ok && model != "" && (w.ResetsAt == 0 || w.ResetsAt > now.Unix()) &&
				(w.Status == "rejected" || w.Utilization >= orDefault(b.OwnFull, ownFull)) {
				ends = append(ends, w.ResetsAt)
			}
			if slices.Contains(ends, 0) {
				continue
			}
			for _, e := range ends {
				at = max(at, e)
			}
		}
		if at > now.Unix() && (when == 0 || at < when) {
			first, when = n, at
		}
	}
	return first, when
}

// sweepNoRoom ends each stretch with no room that is over: an account read
// has room again for a new session of its model, or the first was to by now.
func (b *Bindings) sweepNoRoom(now time.Time) {
	if b.Wait && !b.taken {
		return
	}
	for m, s := range b.noRoom {
		over := s.Until != 0 && s.Until <= now.Unix() || b.readRoom(m, now)
		if over {
			delete(b.noRoom, m)
			b.changed = true
		}
	}
}

// readRoom says whether an account read has room for a new session of
// the model: one never read ends no stretch, as a meter that starts again
// knows the accounts' rests before their readings.
func (b *Bindings) readRoom(model string, now time.Time) bool {
	for _, n := range b.candidates("", "", model, "", now) {
		if _, until := b.resting(n, model, now); until != 0 {
			continue
		}
		if has, known := b.room(n, model, now); has && known {
			return true
		}
	}
	return false
}

// restoreNoRoom takes up a stretch a rest or a line of a meter before
// this found, where the table it kept does not have it.
// One that found room ends the stretch of its model, as judgeRoom does.
func (b *Bindings) restoreNoRoom(w Would, now time.Time) {
	if w.NoRoom != nil && !*w.NoRoom {
		delete(b.noRoom, w.Model)
		delete(b.noRoom, "")
		return
	}
	if w.NoRoom == nil || (w.RoomAt != 0 && w.RoomAt <= now.Unix()) {
		return
	}
	if _, known := b.noRoomOf(w.Model, now); known {
		return
	}
	since := w.At
	if w.NoRoomSince != nil {
		since = *w.NoRoomSince
	}
	if b.noRoom == nil {
		b.noRoom = map[string]NoRoom{}
	}
	if len(b.noRoom) <= mostModels {
		b.noRoom[w.Model] = NoRoom{Since: since, Until: w.RoomAt}
	}
}
