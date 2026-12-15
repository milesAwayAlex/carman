package records

import (
	"context"
	"encoding/json"

	"carman/internal/dispatch"
	"carman/internal/dispatch/meter"
)

// UsageLog is what the projection of the meter's records reads.
type UsageLog interface {
	EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error)
	Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error)
	Mark(ctx context.Context, name string, v any) (bool, error)
	SetMark(ctx context.Context, name string, v any) error
}

// projectMark is where the projection has read the log to.
const projectMark = "lifecycle.observed"

// Project takes the meter's records (model.usage) that arrived since it
// last did into the sessions' records: each session's last request, its
// prompt and its usage. A record already taken is not counted again,
// even by two dispatchers at once. With no mark yet it begins at the
// latest record: what came before any session of these was started is
// none of theirs.
func (s *Service) Project(ctx context.Context, log UsageLog) error {
	var after int64
	ok, err := log.Mark(ctx, projectMark, &after)
	if err != nil {
		return err
	}
	if !ok {
		last, err := log.Last(ctx, meter.TypeModelUsage, 1)
		if err != nil {
			return err
		}
		if len(last) == 1 {
			after = last[0].Seq
		}
		return log.SetMark(ctx, projectMark, after)
	}
	for {
		recs, err := log.EventsOfTypes(ctx, after, []string{meter.TypeModelUsage}, 500)
		if err != nil {
			return err
		}
		for _, r := range recs {
			var m meter.Record
			if json.Unmarshal(r.Data, &m) == nil && len(m.Seen) > 0 {
				seen := map[string]Seen{}
				for id, v := range m.Seen {
					if v != nil {
						o := Seen{Seq: r.Seq, Agent: m.Agent, Last: v.Last, Prompt: v.Prompt, Weighted: v.Weighted}
						for c, at := range v.Conversations {
							if at != nil {
								if o.Conversations == nil {
									o.Conversations = map[string]SeenAt{}
								}
								o.Conversations[c] = SeenAt{Last: at.Last, Prompt: at.Prompt}
							}
						}
						seen[id] = o
					}
				}
				if err := s.Observe(ctx, seen); err != nil {
					return err
				}
			}
			after = r.Seq
		}
		if len(recs) > 0 {
			if err := log.SetMark(ctx, projectMark, after); err != nil {
				return err
			}
		}
		if len(recs) < 500 {
			return nil
		}
	}
}
