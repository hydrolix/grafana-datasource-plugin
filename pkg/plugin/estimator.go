package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/models"
	"golang.org/x/sync/errgroup"
)

const defaultCatalogTimeout = 5 * time.Second

// maxConcurrentCatalogQueries caps the catalog queries one estimate runs at once.
const maxConcurrentCatalogQueries = 8

const (
	catalogTimeoutSetting = "hdx_query_catalog_timeout_ms"
	maxPartitionsSetting  = "hdx_query_max_partitions"
	msgEstimateTimedOut   = "timed out"
)

// ScanEstimator backs the /estimate resource.
type ScanEstimator struct {
	interpolator     *HdxInterpolator
	metadataProvider *MetadataProvider
	thresholds       models.ScanEstimateSettings
}

func NewScanEstimator(interp *HdxInterpolator, md *MetadataProvider, thresholds models.ScanEstimateSettings) *ScanEstimator {
	return &ScanEstimator{interpolator: interp, metadataProvider: md, thresholds: thresholds}
}

// Estimate reports problems in the result; it returns an error only when the
// caller is gone.
func (estimator *ScanEstimator) Estimate(ctx context.Context, query models.HdxQuery) (models.EstimateResult, error) {
	estimateCtx, cancel := context.WithTimeout(ctx, catalogTimeout(query))
	defer cancel()

	sql, err := estimator.interpolator.interpolate(estimateCtx, &query)
	if err != nil {
		return estimateFailure(ctx, estimateCtx, err)
	}

	stmts, parseErr := parser.NewParser(sql).ParseStmts()
	if parseErr != nil || len(stmts) != 1 {
		return models.EstimateResult{Skipped: true}, nil
	}
	selectQuery, ok := stmts[0].(*parser.SelectQuery)
	if !ok {
		return models.EstimateResult{Skipped: true}, nil
	}

	reads, err := tableReads(estimateCtx, selectQuery, query.QuerySettings, query.Headers,
		estimator.metadataProvider.GetPK, estimator.metadataProvider.QueryAliases)
	if errors.Is(err, errUnestimable) {
		return models.EstimateResult{Skipped: true}, nil
	}
	if err != nil {
		return estimateFailure(ctx, estimateCtx, err)
	}

	// A table read more than once is queried once and counted per read.
	var distinctReads []tableRead
	for _, read := range reads {
		if !slices.Contains(distinctReads, read) {
			distinctReads = append(distinctReads, read)
		}
	}
	counts := make([]catalogCounts, len(distinctReads))
	group, groupCtx := errgroup.WithContext(estimateCtx)
	group.SetLimit(maxConcurrentCatalogQueries)
	for index, read := range distinctReads {
		group.Go(func() error {
			var err error
			counts[index], err = estimator.countCatalog(groupCtx, query, read)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return estimateFailure(ctx, estimateCtx, err)
	}

	var result models.EstimateResult
	for _, read := range reads {
		readCounts := counts[slices.Index(distinctReads, read)]
		result.Partitions += readCounts.partitions
		result.Rows += readCounts.rows
		result.Bytes += readCounts.bytes
		result.WholeTable = result.WholeTable || read.filter == ""
	}
	result.Tier = estimator.thresholds.Rate(result.Partitions, result.Bytes)
	if limit, ok := positiveSetting(query, maxPartitionsSetting); ok && result.Partitions > limit {
		result.MaxPartitions = limit
	}
	return result, nil
}

type catalogCounts struct{ partitions, rows, bytes uint64 }

func (estimator *ScanEstimator) countCatalog(ctx context.Context, query models.HdxQuery, read tableRead) (catalogCounts, error) {
	payload := map[string]any{
		"rawSql":        catalogSQL(read),
		"format":        1,
		"querySettings": query.QuerySettings,
	}
	frame, err := estimator.metadataProvider.executeQueryJSON(withoutInterpolation(ctx), query.Headers, payload, "scan_estimate")
	if err != nil {
		return catalogCounts{}, err
	}
	return readCatalogCounts(frame)
}

func catalogSQL(read tableRead) string {
	var from strings.Builder
	if read.database != "" {
		from.WriteString("`" + read.database + "`.")
	}
	from.WriteString("`" + read.table + "#.catalog`")
	sql := "SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM " + from.String()
	if read.filter != "" {
		sql += " WHERE " + read.filter
	}
	return sql
}

// readCatalogCounts reads partitions, rows and bytes from the first row.
func readCatalogCounts(frame *data.Frame) (catalogCounts, error) {
	if frame == nil || len(frame.Fields) < 3 ||
		slices.ContainsFunc(frame.Fields[:3], func(field *data.Field) bool { return field.Len() == 0 }) {
		return catalogCounts{}, errors.New("catalog query returned no counts")
	}
	var values [3]uint64
	for index := range values {
		value, err := counterValue(frame.Fields[index].At(0))
		if err != nil {
			return catalogCounts{}, err
		}
		values[index] = value
	}
	return catalogCounts{partitions: values[0], rows: values[1], bytes: values[2]}, nil
}

func counterValue(cell any) (uint64, error) {
	switch typed := cell.(type) {
	case nil:
		return 0, nil // sum() over no partitions is NULL
	case uint64:
		return typed, nil
	case *uint64:
		if typed == nil {
			return 0, nil
		}
		return *typed, nil
	case int64:
		if typed >= 0 {
			return uint64(typed), nil
		}
	case float64:
		if typed >= 0 {
			return uint64(typed), nil
		}
	}
	return 0, fmt.Errorf("catalog count has unexpected value %v (%T)", cell, cell)
}

// catalogTimeout is the hdx_query_catalog_timeout_ms setting, else the default.
func catalogTimeout(query models.HdxQuery) time.Duration {
	if millis, ok := positiveSetting(query, catalogTimeoutSetting); ok && millis <= uint64(time.Duration(1<<62)/time.Millisecond) {
		return time.Duration(millis) * time.Millisecond
	}
	return defaultCatalogTimeout
}

func positiveSetting(query models.HdxQuery, name string) (uint64, bool) {
	for _, setting := range query.QuerySettings {
		if setting.Setting != name {
			continue
		}
		value, err := strconv.ParseUint(strings.TrimSpace(setting.Value), 10, 64)
		return value, err == nil && value > 0
	}
	return 0, false
}

// estimateFailure treats any timeout as unavailable: sqlds applies the
// datasource's own query timeout, which may expire before ours.
func estimateFailure(ctx, estimateCtx context.Context, err error) (models.EstimateResult, error) {
	switch {
	case ctx.Err() != nil:
		return models.EstimateResult{}, ctx.Err()
	case estimateCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return models.EstimateResult{Unavailable: msgEstimateTimedOut}, nil
	default:
		return models.EstimateResult{Unavailable: errorText(err)}, nil
	}
}
