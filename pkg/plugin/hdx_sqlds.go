package plugin

import (
	"context"
	"errors"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/instancemgmt"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/grafana/sqlds/v5"
	"github.com/hydrolix/plugin/pkg/plugin/exchange"
	"github.com/hydrolix/plugin/pkg/plugin/models"
)

// connectionCacheTTL is the per-entry TTL for the per-user *sql.DB cache.
// Matches the fork's hardcoded one-hour choice; see C3's design D7.
const connectionCacheTTL = time.Hour

// HdxSqlDatasource is the Hydrolix plugin's wrapper around sqlds.SQLDatasource.
// It centralises extension-point wiring (Interpolator, ConnectionCacheFactory,
// MetadataProvider) and per-instance configuration in one constructor.
//
// The embedded *sqlds.SQLDatasource promotes its public methods (Dispose,
// GetDBFromQuery, the Interpolator field, …) so call sites continue to use the
// upstream surface. QueryData and CheckHealth are the wrapper's own. QueryData
// always calls the embedded method and adds notices to what it returns;
// CheckHealth calls it only for a datasource that does not forward user
// identity (see CheckHealth).
//
// Settings holds the parsed plugin settings (parsed once at construction).
// MetadataProvider reads Settings.DefaultDatabase via DefaultDatabase(); a
// nil Settings indicates parse failure (kept as a foreground error rather
// than crashing instance construction).
type HdxSqlDatasource struct {
	*sqlds.SQLDatasource
	// Settings is the parsed plugin settings (nil on parse failure).
	Settings *models.PluginSettings
	// instanceSettings holds the original DataSourceInstanceSettings used
	// to synthesise requests in MetadataProvider.executeQueryJSON.
	instanceSettings backend.DataSourceInstanceSettings
	// driver is kept so CheckHealth can ask what this process is configured
	// for, which is the only thing it can honestly report for a mode whose
	// credential belongs to a signed-in user.
	driver sqlds.Driver
	// Validator shares the interpolator and metadata caches with queries.
	Validator *QueryValidator
	// Estimator backs the experimental /estimate resource.
	Estimator *ScanEstimator
}

// NewHdxSqlDatasource constructs the wrapper. settings.UID is captured by the
// ConnectionCacheFactory closure so the cache can recognise the bootstrap
// key (`<uid>-default`) and exempt it from TTL eviction. The factory runs
// per call to sqlds.NewDatasource, so each (re)configuration of the
// instance gets a fresh per-instance cache.
//
// settings.JSONData is parsed once into models.PluginSettings; parse failure
// leaves wrapper.Settings == nil so MetadataProvider's DefaultDatabase()
// returns "" and downstream callers surface a clear error rather than
// crashing on a nil deref.
func NewHdxSqlDatasource(driver sqlds.Driver, settings backend.DataSourceInstanceSettings) *HdxSqlDatasource {
	var parsed *models.PluginSettings
	if p, err := models.NewPluginSettings(context.Background(), settings); err != nil {
		log.DefaultLogger.Warn("failed to parse plugin settings; metadata lookups will fail", "err", err)
	} else {
		parsed = &p
	}

	ds := sqlds.NewDatasource(driver)
	ds.EnableMultipleConnections = true
	ds.ConnectionCacheFactory = func() sqlds.ConnectionCache {
		return NewTTLConnectionCache(settings.UID, connectionCacheTTL)
	}

	wrapper := &HdxSqlDatasource{
		SQLDatasource:    ds,
		Settings:         parsed,
		instanceSettings: settings,
		driver:           driver,
	}
	// MetadataProvider closes over the wrapper (for QueryData routing and
	// DefaultDatabase access); the interpolator references the provider.
	// Order matters: the wrapper must exist before NewMetadataProvider.
	// ds.Interpolator is a func field; we install the method value, which
	// overrides the default sqlds.NewDatasource wires in.
	md := NewMetadataProvider(wrapper)
	interp := NewHdxInterpolator(md, Macros)
	if parsed != nil {
		interp.defaultRound = usableDefaultRound(parsed.DefaultRound)
	}
	ds.Interpolator = interp.Interpolate
	wrapper.Validator = NewQueryValidator(interp, md)
	estimateSettings := models.DefaultScanEstimateSettings()
	if parsed != nil {
		estimateSettings = parsed.ScanEstimate
	}
	wrapper.Estimator = NewScanEstimator(interp, md, estimateSettings)
	return wrapper
}

// QueryData runs the request through the embedded sqlds QueryData, which stays
// the only query path, then adds a warning to each query that left out an ad
// hoc filter applying nowhere (see skippedFilters). The recorder is per call: a
// metadata query issued through QueryData while a panel query runs records into
// its own, so neither call sees the other's notices.
func (ds *HdxSqlDatasource) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	skipped := newSkippedFilters()
	resp, err := ds.SQLDatasource.QueryData(withSkippedFilters(ctx, skipped), req)
	skipped.attachNotices(resp)
	return resp, err
}

// CheckHealth answers Save & test.
//
// For a mode whose credential belongs to the signed-in user, the upstream check
// is not merely unhelpful, it is misleading: it runs on the bootstrap
// connection, which has no user, so a perfectly good datasource reports
// degraded health and a broken one could report success. Worse, a green tick
// would read as "your access works" when nothing about anyone's access was
// tested.
//
// So for the forwarding modes this reports what it can actually establish —
// whether this Grafana has an exchange configuration at all — and says
// plainly that a person's access is proven by running a query, not here.
//
// It deliberately does not say whether a delegate exists for THIS host. The
// credential map is instance-wide, and on a shared Grafana an org admin can
// point a datasource at any hostname and press Save & test; a per-host answer
// would tell them which other customers' clusters this instance serves. A host
// with no delegate therefore passes here and fails in its first panel.
func (ds *HdxSqlDatasource) CheckHealth(ctx context.Context, req *backend.CheckHealthRequest) (*backend.CheckHealthResult, error) {
	if ds.Settings == nil || !forwardsUserIdentity(ds.Settings.CredentialsType) {
		res, err := ds.SQLDatasource.CheckHealth(ctx, req)
		// sqlds pings the connection the instance already holds and answers
		// with the ping's error as text. A cluster that stopped answering
		// after the instance was built fails here rather than in Connect, so
		// the same fixed messages apply.
		if err == nil && res != nil && res.Status == backend.HealthStatusError {
			log.DefaultLogger.Error("health check failed", "error", res.Message)
			res.Message = connectFailure(errors.New(res.Message)).Error()
		}
		return res, err
	}

	if ds.Settings.CredentialsType != exchange.CredentialsType {
		// Plain forwarding: nothing to check here at all, and the upstream
		// check would have failed on the bootstrap connection's missing
		// credential.
		return &backend.CheckHealthResult{
			Status:  backend.HealthStatusOk,
			Message: "This data source queries as the signed-in user. Open a panel to confirm access: a connection test carries no user.",
		}, nil
	}

	hdx, ok := ds.driver.(*Hydrolix)
	if !ok || hdx.exchangeSource == nil {
		reason := "this Grafana has no token-exchange configuration"
		if ok && hdx.exchangeConfigErr != nil {
			reason = hdx.exchangeConfigErr.Error()
		}
		return &backend.CheckHealthResult{
			Status:  backend.HealthStatusError,
			Message: "Token exchange is not configured on this Grafana: " + reason,
		}, nil
	}

	return &backend.CheckHealthResult{
		Status:  backend.HealthStatusOk,
		Message: "Open a panel to confirm access: a connection test carries no signed-in user, so it cannot check anyone's permissions.",
	}, nil
}

// InstanceSettings returns the original DataSourceInstanceSettings captured
// at construction. Satisfies metadataDS so MetadataProvider can build the
// PluginContext for synthetic schema-query requests.
func (ds *HdxSqlDatasource) InstanceSettings() backend.DataSourceInstanceSettings {
	return ds.instanceSettings
}

// DefaultDatabase returns the configured default database, or "" when the
// plugin settings failed to parse. Returning "" rather than panicking keeps
// the error path explicit: callers detect the missing default and surface
// a useful error to the operator.
func (ds *HdxSqlDatasource) DefaultDatabase() string {
	if ds.Settings == nil {
		return ""
	}
	return ds.Settings.DefaultDatabase
}

// NewDatasource overrides the embedded SQLDatasource.NewDatasource so the
// per-instance instancemgmt.Instance is the *HdxSqlDatasource wrapper, not
// the inner *sqlds.SQLDatasource. The Grafana SDK stores whatever this
// returns, so the wrapper has to be what callers receive when they fetch
// the instance back from instancemgmt.
func (ds *HdxSqlDatasource) NewDatasource(ctx context.Context, settings backend.DataSourceInstanceSettings) (instancemgmt.Instance, error) {
	if _, err := ds.SQLDatasource.NewDatasource(ctx, settings); err != nil {
		return nil, err
	}
	return ds, nil
}
