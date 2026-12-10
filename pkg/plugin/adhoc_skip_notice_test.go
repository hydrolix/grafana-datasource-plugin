package plugin

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func recordingContext(s *skippedFilters, refID string) context.Context {
	return withQueryRefID(withSkippedFilters(context.Background(), s), refID)
}

func TestQueriesRecordConcurrentlyAndSeparately(t *testing.T) {
	s := newSkippedFilters()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			rec := filterRecordFrom(recordingContext(s, fmt.Sprintf("Q%d", i)))
			rec.missing(fmt.Sprintf("k%d", i), "db.logs")
			rec.applied("shared")
		})
	}
	wg.Wait()

	for i := range 20 {
		keys, table := s.report(fmt.Sprintf("Q%d", i))
		assert.Equal(t, []string{fmt.Sprintf("k%d", i)}, keys)
		assert.Equal(t, "db.logs", table)
	}
}

func TestAKeyAppliedByAnotherMacroIsNotReported(t *testing.T) {
	s := newSkippedFilters()
	rec := filterRecordFrom(recordingContext(s, "A"))
	rec.missing("k", "db.logs")
	rec.missing("other", "db.logs")
	rec.applied("k")

	keys, _ := s.report("A")
	assert.Equal(t, []string{"other"}, keys)
}

func TestAQueryThatRecordedNothingReportsNothing(t *testing.T) {
	keys, table := newSkippedFilters().report("A")
	assert.Empty(t, keys)
	assert.Empty(t, table)
}

func TestRecordingWithoutARecorderOrRefIDDoesNothing(t *testing.T) {
	assert.Nil(t, filterRecordFrom(context.Background()), "no recorder, no refID")
	assert.Nil(t, filterRecordFrom(withQueryRefID(context.Background(), "A")), "no recorder")
	assert.Nil(t, filterRecordFrom(withSkippedFilters(context.Background(), newSkippedFilters())), "no refID")

	var rec *filterRecord
	assert.NotPanics(t, func() {
		rec.applied("k")
		rec.missing("k", "db.logs")
	})
}

func TestMutateQueryPutsTheRefIDOnTheContext(t *testing.T) {
	h := NewHydrolix()
	for name, body := range map[string]string{
		"valid JSON":   `{"rawSql":"SELECT 1"}`,
		"invalid JSON": `{`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, _ := h.MutateQuery(context.Background(), backend.DataQuery{RefID: "B", JSON: []byte(body)})
			refID, ok := ctx.Value(queryRefIDKey{}).(string)
			require.True(t, ok)
			assert.Equal(t, "B", refID)
		})
	}
}
