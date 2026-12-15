package plugin

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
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
	filters := s.queries[refID]
	if filters == nil {
		filters = &queryFilters{applied: map[string]struct{}{}, missing: map[string]struct{}{}}
		s.queries[refID] = filters
	}
	return filters
}

// report answers, for one query, the keys left out everywhere that the ad hoc
// table lacks, sorted, and that table. A key any macro in the query applied is
// not reported.
func (s *skippedFilters) report(refID string) ([]string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	filters := s.queries[refID]
	if filters == nil {
		return nil, ""
	}
	var keys []string
	for key := range filters.missing {
		if _, ok := filters.applied[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, filters.table
}

type skippedFiltersKey struct{}

type queryRefIDKey struct{}

func withSkippedFilters(ctx context.Context, skipped *skippedFilters) context.Context {
	return context.WithValue(ctx, skippedFiltersKey{}, skipped)
}

func withQueryRefID(ctx context.Context, refID string) context.Context {
	return context.WithValue(ctx, queryRefIDKey{}, refID)
}

// filterRecord is one query's view of the recorder. It is nil when the context
// carries no recorder or no refID, as for the /interpolate and /validate
// resources, and every method on a nil record does nothing.
type filterRecord struct {
	skipped *skippedFilters
	refID   string
}

func filterRecordFrom(ctx context.Context) *filterRecord {
	skipped, _ := ctx.Value(skippedFiltersKey{}).(*skippedFilters)
	refID, ok := ctx.Value(queryRefIDKey{}).(string)
	if skipped == nil || !ok {
		return nil
	}
	return &filterRecord{skipped: skipped, refID: refID}
}

func (r *filterRecord) applied(key string) {
	if r == nil {
		return
	}
	r.skipped.mu.Lock()
	defer r.skipped.mu.Unlock()
	r.skipped.query(r.refID).applied[key] = struct{}{}
}

// missing records a key the macro left out and the ad hoc table lacks.
func (r *filterRecord) missing(key, table string) {
	if r == nil {
		return
	}
	r.skipped.mu.Lock()
	defer r.skipped.mu.Unlock()
	filters := r.skipped.query(r.refID)
	filters.missing[key] = struct{}{}
	filters.table = table
}

// attachNotices adds one warning to each query in resp that reported keys.
// Grafana's panel header keeps one notice per severity, so a query's keys share
// one notice, on its first frame. A query that failed gets none: its error is
// what the panel shows.
func (s *skippedFilters) attachNotices(resp *backend.QueryDataResponse) {
	if resp == nil {
		return
	}
	for refID, res := range resp.Responses {
		if res.Error != nil {
			continue
		}
		keys, table := s.report(refID)
		if len(keys) == 0 {
			continue
		}
		if len(res.Frames) == 0 {
			// A time series query with no rows returns no frames at all.
			frame := data.NewFrame("")
			frame.RefID = refID
			res.Frames = data.Frames{frame}
		}
		first := res.Frames[0]
		if first.Meta == nil {
			first.Meta = &data.FrameMeta{}
		}
		first.Meta.Notices = append(first.Meta.Notices, skipNotice(keys, table))
		resp.Responses[refID] = res
	}
}

// skipNoticeMaxKeys caps the keys a notice names; the rest are counted.
const skipNoticeMaxKeys = 5

// skipNotice says which filters applied nowhere. It names keys only: filter
// values are what the user typed, and the panel does not need them echoed.
func skipNotice(keys []string, table string) data.Notice {
	named := keys
	if len(named) > skipNoticeMaxKeys {
		named = named[:skipNoticeMaxKeys]
	}
	quoted := make([]string, len(named))
	for i, key := range named {
		quoted[i] = strconv.Quote(key)
	}
	list := strings.Join(quoted, ", ")
	if rest := len(keys) - len(named); rest > 0 {
		list += fmt.Sprintf(" and %d more", rest)
	}

	text := fmt.Sprintf("Ad hoc filter %s was not applied: %s has no such column. "+
		"It may have been removed or renamed, or added after the plugin last read the table's columns.", list, table)
	if len(keys) > 1 {
		text = fmt.Sprintf("Ad hoc filters %s were not applied: %s has no such columns. "+
			"They may have been removed or renamed, or added after the plugin last read the table's columns.", list, table)
	}
	return data.Notice{Severity: data.NoticeSeverityWarning, Text: text, Inspect: data.InspectTypeMeta}
}
