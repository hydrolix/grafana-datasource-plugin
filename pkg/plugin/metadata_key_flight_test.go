package plugin

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// When a key-map entry expires, every filtered panel on the dashboard misses at
// the same moment. They must share one DESCRIBE, and a panel that goes away
// while it runs must not fail the others.

// gatedTable answers DESCRIBE with `UA String` once its gate opens, counts
// calls, and honours its context the way the real datasource does.
type gatedTable struct {
	calls   atomic.Int32
	started chan struct{}
	once    sync.Once
	gate    chan struct{}
}

func newGatedTable() *gatedTable {
	return &gatedTable{started: make(chan struct{}), gate: make(chan struct{})}
}

func (g *gatedTable) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	g.calls.Add(1)
	g.once.Do(func() { close(g.started) })
	select {
	case <-g.gate:
		return respondWith(frameOf([]string{"UA"}, []string{"String"}), req.Queries[0].RefID), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *gatedTable) InstanceSettings() backend.DataSourceInstanceSettings {
	return backend.DataSourceInstanceSettings{}
}

func (g *gatedTable) DefaultDatabase() string { return "" }

func TestSimultaneousKeyMissesShareOneDescribe(t *testing.T) {
	table := newGatedTable()
	p := NewMetadataProvider(table)

	const callers = 10
	results := make([]map[string]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			results[i], errs[i] = p.GetKeys(context.Background(), nil, "hydro.logs")
		})
	}
	<-table.started
	time.Sleep(50 * time.Millisecond) // let every caller reach the lookup
	close(table.gate)
	wg.Wait()

	assert.Equal(t, int32(1), table.calls.Load(), "the panels share one DESCRIBE")
	for i := range callers {
		require.NoError(t, errs[i])
		assert.Equal(t, map[string]string{"UA": "String"}, results[i])
	}
}

func TestACancelledCallerDoesNotFailTheOthers(t *testing.T) {
	table := newGatedTable()
	p := NewMetadataProvider(table)

	first, cancelFirst := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() {
		_, err := p.GetKeys(first, nil, "hydro.logs")
		firstErr <- err
	}()
	<-table.started

	type result struct {
		keys map[string]string
		err  error
	}
	second := make(chan result, 1)
	go func() {
		keys, err := p.GetKeys(context.Background(), nil, "hydro.logs")
		second <- result{keys, err}
	}()
	time.Sleep(50 * time.Millisecond) // let the second caller join

	cancelFirst()
	require.ErrorIs(t, <-firstErr, context.Canceled, "the cancelled caller stops waiting")
	close(table.gate)

	got := <-second
	require.NoError(t, got.err, "the first caller's cancellation must not fail the others")
	assert.Equal(t, map[string]string{"UA": "String"}, got.keys)
	assert.Equal(t, int32(1), table.calls.Load())
}

func TestAFailedKeyReReadFailsTheMacro(t *testing.T) {
	const ttl = 50 * time.Millisecond
	var failing atomic.Bool
	ds := &fakeMetadataDS{
		queryDataFn: func(_ context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
			if failing.Load() {
				return nil, errors.New("cluster unavailable")
			}
			return respondWith(frameOf([]string{"UA"}, []string{"String"}), req.Queries[0].RefID), nil
		},
	}
	p := newMetadataProvider(ds, ttl)
	query := &models.HdxQuery{
		Filters: []models.AdHocFilter{{Key: "UA", Operator: "=", Value: "Mozilla"}},
	}
	filter := func() (string, error) {
		return AdHocFilterMacro(context.Background(), query, []string{"hydro.logs"}, parser.Pos(0), p)
	}

	got, err := filter()
	require.NoError(t, err)
	require.Contains(t, got, "UA")

	time.Sleep(2 * ttl)
	failing.Store(true)
	got, err = filter()
	require.Error(t, err, "a failed re-read must fail the query, not drop the filter")
	assert.NotEqual(t, "1=1", got)

	failing.Store(false)
	_, err = p.GetKeys(context.Background(), nil, "hydro.logs")
	require.NoError(t, err)
	assert.Equal(t, 4, ds.callCount, "one read, a failed one tried twice, and a new read: the failure was not stored")
}

func TestOneFailedDescribeDoesNotFailThePanels(t *testing.T) {
	var calls atomic.Int32
	started, gate := make(chan struct{}), make(chan struct{})
	p := NewMetadataProvider(&fakeMetadataDS{
		queryDataFn: func(_ context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-gate
				return nil, errors.New("connection reset")
			}
			return respondWith(frameOf([]string{"UA"}, []string{"String"}), req.Queries[0].RefID), nil
		},
	})

	const callers = 5
	errs := make([]error, callers)
	results := make([]map[string]string, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() { results[i], errs[i] = p.GetKeys(context.Background(), nil, "hydro.logs") })
	}
	<-started
	time.Sleep(50 * time.Millisecond) // let every caller join
	close(gate)
	wg.Wait()

	for i := range callers {
		require.NoError(t, errs[i])
		assert.Equal(t, map[string]string{"UA": "String"}, results[i])
	}
	assert.Equal(t, int32(2), calls.Load(), "the panels share the failed read and its one retry")
}

func TestEachUsersKeyMapExpiresOnItsOwnSchedule(t *testing.T) {
	const ttl = 300 * time.Millisecond
	alice, bob := forwardedHeaders("user-alice"), forwardedHeaders("user-bob")
	bobsToken := bob.Get(backend.OAuthIdentityTokenHeaderName)

	var mu sync.Mutex
	reads := map[string]int{}
	ds := &fakeMetadataDS{
		queryDataFn: func(_ context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
			who, columns := "alice", []string{"UA"}
			if req.GetHTTPHeader(backend.OAuthIdentityTokenHeaderName) == bobsToken {
				who, columns = "bob", []string{"UA", "userAgent"}
			}
			mu.Lock()
			reads[who]++
			mu.Unlock()
			types := make([]string, len(columns))
			for i := range types {
				types[i] = "String"
			}
			return respondWith(frameOf(columns, types), req.Queries[0].RefID), nil
		},
	}
	p := newMetadataProvider(ds, ttl)
	ctx := context.Background()

	aliceKeys, err := p.GetKeys(ctx, alice, "hydro.logs")
	require.NoError(t, err)
	time.Sleep(ttl / 2)
	bobKeys, err := p.GetKeys(ctx, bob, "hydro.logs")
	require.NoError(t, err)
	assert.NotContains(t, aliceKeys, "userAgent")
	assert.Contains(t, bobKeys, "userAgent")

	// Alice's entry is now 1.1 TTL old, Bob's 0.6 TTL.
	time.Sleep(ttl/2 + ttl/10)
	aliceKeys, err = p.GetKeys(ctx, alice, "hydro.logs")
	require.NoError(t, err)
	_, err = p.GetKeys(ctx, bob, "hydro.logs")
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, reads["alice"], "Alice's entry expired and was read again")
	assert.Equal(t, 1, reads["bob"], "Bob's entry expires on its own schedule")
	assert.NotContains(t, aliceKeys, "userAgent", "Alice is never served Bob's map")
}

// panickingTable is a gatedTable whose DESCRIBE panics while panicking is set,
// as a bug in MutateQueryData or the SQL parser would.
type panickingTable struct {
	*gatedTable
	panicking atomic.Bool
}

func (p *panickingTable) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	resp, err := p.gatedTable.QueryData(ctx, req)
	if p.panicking.Load() {
		panic("cannot plan DESCRIBE (SELECT secret FROM hydro.logs)")
	}
	return resp, err
}

// The shared lookup runs on singleflight's goroutine, out of reach of the
// recovers in sqlds and the SDK, and singleflight re-panics it where nothing
// can recover it. A panic there must fail the callers, not end the plugin.
func TestAPanickingKeyLookupFailsItsCallersNotThePlugin(t *testing.T) {
	table := &panickingTable{gatedTable: newGatedTable()}
	table.panicking.Store(true)
	p := NewMetadataProvider(table)

	const callers = 2
	errs := make([]error, callers)
	var wg sync.WaitGroup
	wg.Go(func() { _, errs[0] = p.GetKeys(context.Background(), nil, "hydro.logs") })
	<-table.started
	wg.Go(func() { _, errs[1] = p.GetKeys(context.Background(), nil, "hydro.logs") })
	time.Sleep(50 * time.Millisecond) // let the second caller join the flight
	close(table.gate)
	wg.Wait()

	assert.Equal(t, int32(1), table.calls.Load(), "both callers waited on one lookup")
	for _, err := range errs {
		require.ErrorIs(t, err, errKeyLookupPanicked, "every waiter gets the failure")
		assert.NotContains(t, err.Error(), "SELECT secret", "the panic value stays in the server log")
	}
	assert.Nil(t, peekKeys(p, "hydro.logs"), "a failure is not stored")

	table.panicking.Store(false)
	keys, err := p.GetKeys(context.Background(), nil, "hydro.logs")
	require.NoError(t, err, "the next miss reads again")
	assert.Equal(t, map[string]string{"UA": "String"}, keys)
	assert.Equal(t, int32(2), table.calls.Load())
}
