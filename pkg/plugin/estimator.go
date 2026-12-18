package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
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

	stmts, parseErr := parser.NewParser(query.RawSQL).ParseStmts()
	if parseErr != nil {
		return estimateSkipped(parseFailure(parseErr)), nil
	}
	var selectQuery *parser.SelectQuery
	if len(stmts) == 1 {
		selectQuery, _ = stmts[0].(*parser.SelectQuery)
	}
	if selectQuery == nil {
		return estimateSkipped("not a single SELECT statement"), nil
	}

	reads, err := tableReads(estimateCtx, selectQuery, estimator.interpolator.macroTimeRange(&query), query.Headers,
		estimator.metadataProvider.GetPK, estimator.metadataProvider.queryColumns)
	if errors.Is(err, errUnestimable) {
		return estimateSkipped(err.Error()), nil
	}
	if err != nil {
		return estimateFailure(ctx, estimateCtx, err)
	}

	// An identical read (table and window) is queried once and counted per read.
	var distinctReads []tableRead
	distinctIndex := map[tableRead]int{}
	for _, read := range reads {
		if _, seen := distinctIndex[read]; !seen {
			distinctIndex[read] = len(distinctReads)
			distinctReads = append(distinctReads, read)
		}
	}
	counts := make([]catalogCounts, len(distinctReads))
	group, groupCtx := errgroup.WithContext(estimateCtx)
	group.SetLimit(maxConcurrentCatalogQueries)
	for index, read := range distinctReads {
		group.Go(func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = fmt.Errorf("catalog query panicked: %v", recovered)
				}
			}()
			counts[index], err = estimator.countCatalog(groupCtx, query, read)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return estimateFailure(ctx, estimateCtx, err)
	}

	var result models.EstimateResult
	for _, read := range reads {
		readCounts := counts[distinctIndex[read]]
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
	sql, err := catalogSQL(read)
	if err != nil {
		return catalogCounts{}, err
	}
	payload := map[string]any{
		"rawSql":        sql,
		"format":        1,
		"querySettings": query.QuerySettings,
	}
	frame, err := estimator.metadataProvider.executeQueryJSON(withoutInterpolation(ctx), query.Headers, payload, "scan_estimate")
	if err != nil {
		return catalogCounts{}, err
	}
	return readCatalogCounts(frame)
}

func catalogSQL(read tableRead) (string, error) {
	from, err := quoteIdentifier(read.table + "#.catalog")
	if err != nil {
		return "", err
	}
	if read.database != "" {
		database, err := quoteIdentifier(read.database)
		if err != nil {
			return "", err
		}
		from = database + "." + from
	}
	sql := "SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM " + from
	if read.filter != "" {
		sql += " WHERE " + read.filter
	}
	return sql, nil
}

// readCatalogCounts reads partitions, rows and bytes from the first row. The
// sums are NULL only over no partitions.
func readCatalogCounts(frame *data.Frame) (catalogCounts, error) {
	if frame == nil || len(frame.Fields) < 3 ||
		slices.ContainsFunc(frame.Fields[:3], func(field *data.Field) bool { return field.Len() == 0 }) {
		return catalogCounts{}, errors.New("catalog query returned no counts")
	}
	names := [3]string{"partition count", "row sum", "byte sum"}
	var values [3]uint64
	for index := range values {
		value, isNull, err := counterValue(frame.Fields[index].At(0))
		if err != nil {
			return catalogCounts{}, err
		}
		if isNull && (index == 0 || values[0] > 0) {
			return catalogCounts{}, fmt.Errorf("catalog %s is NULL", names[index])
		}
		values[index] = value
	}
	return catalogCounts{partitions: values[0], rows: values[1], bytes: values[2]}, nil
}

func counterValue(cell any) (value uint64, isNull bool, err error) {
	switch typed := cell.(type) {
	case nil:
		return 0, true, nil
	case uint64:
		return typed, false, nil
	case *uint64:
		if typed == nil {
			return 0, true, nil
		}
		return *typed, false, nil
	case int64:
		if typed >= 0 {
			return uint64(typed), false, nil
		}
	case float64:
		if typed >= 0 {
			return uint64(typed), false, nil
		}
	}
	return 0, false, fmt.Errorf("catalog count has unexpected value %v (%T)", cell, cell)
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

// estimateFailure treats any timeout as unavailable.
func estimateFailure(ctx, estimateCtx context.Context, err error) (models.EstimateResult, error) {
	result, callerErr := classifyFailure(ctx, estimateCtx, err, models.EstimateResult{Unavailable: msgEstimateTimedOut},
		func(text string) models.EstimateResult { return models.EstimateResult{Unavailable: text} })
	if callerErr == nil {
		timedOut := estimateCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded)
		log.DefaultLogger.Warn("scan estimate unavailable", "error", errorText(err), "timedOut", timedOut)
	}
	return result, callerErr
}

// estimateSkipped logs reason, which must carry no SQL.
func estimateSkipped(reason string) models.EstimateResult {
	log.DefaultLogger.Debug("scan estimate skipped", "reason", reason)
	return models.EstimateResult{Skipped: true}
}

// parseFailure locates a parse error without the SQL its message quotes.
func parseFailure(err error) string {
	var parseError *parser.ParseError
	if errors.As(err, &parseError) {
		return fmt.Sprintf("parse error at line %d:%d", parseError.Line, parseError.Column)
	}
	return "parse error"
}
