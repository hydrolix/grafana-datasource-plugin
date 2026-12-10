package plugin

import (
	"context"
	"slices"
	"sync"
)

// Grafana sends every dashboard filter to every panel, and $__adHocFilter
// leaves out a filter whose column the queried table lacks. That is right on a
// dashboard whose panels read several tables, and wrong-looking when the
// dashboard's own ad hoc table lacks the column too: then the filter applies
// nowhere, and the panel shows rows it does not restrict. skippedFilters
// collects those keys per query so QueryData can say so on the panel.
//
// sqlds hands the macro a per-query context (MutateQuery) but gives
// MutateResponse only the request context and the frames, so the recorder
// lives on the request context, the refID on the per-query one, and the
// wrapper's QueryData attaches what was recorded.

// skippedFilters is one QueryData call's record. sqlds runs each query on its
// own goroutine, hence the mutex.
type skippedFilters struct {
	mu      sync.Mutex
	queries map[string]*queryFilters
}

type queryFilters struct {
	applied map[string]struct{}
	missing map[string]struct{}
	table   string
}

func newSkippedFilters() *skippedFilters {
	return &skippedFilters{queries: map[string]*queryFilters{}}
}

func (s *skippedFilters) query(refID string) *queryFilters {
	q := s.queries[refID]
	if q == nil {
		q = &queryFilters{applied: map[string]struct{}{}, missing: map[string]struct{}{}}
		s.queries[refID] = q
	}
	return q
}

// report answers, for one query, the keys left out everywhere that the ad hoc
// table lacks, sorted, and that table. A key any macro in the query applied is
// not reported.
func (s *skippedFilters) report(refID string) ([]string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queries[refID]
	if q == nil {
		return nil, ""
	}
	var keys []string
	for key := range q.missing {
		if _, ok := q.applied[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, q.table
}

type skippedFiltersKey struct{}

type queryRefIDKey struct{}

func withSkippedFilters(ctx context.Context, s *skippedFilters) context.Context {
	return context.WithValue(ctx, skippedFiltersKey{}, s)
}

func withQueryRefID(ctx context.Context, refID string) context.Context {
	return context.WithValue(ctx, queryRefIDKey{}, refID)
}

// filterRecord is one query's view of the recorder. It is nil when the context
// carries no recorder or no refID, as for the /interpolate and /validate
// resources, and every method on a nil record does nothing.
type filterRecord struct {
	s     *skippedFilters
	refID string
}

func filterRecordFrom(ctx context.Context) *filterRecord {
	s, _ := ctx.Value(skippedFiltersKey{}).(*skippedFilters)
	refID, ok := ctx.Value(queryRefIDKey{}).(string)
	if s == nil || !ok {
		return nil
	}
	return &filterRecord{s: s, refID: refID}
}

func (r *filterRecord) applied(key string) {
	if r == nil {
		return
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.query(r.refID).applied[key] = struct{}{}
}

// missing records a key the macro left out and the ad hoc table lacks.
func (r *filterRecord) missing(key, table string) {
	if r == nil {
		return
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	q := r.s.query(r.refID)
	q.missing[key] = struct{}{}
	q.table = table
}
