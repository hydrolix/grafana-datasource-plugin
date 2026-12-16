package models

import (
	"math"
	"strconv"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// CostTier rates how expensive a query's scan is.
type CostTier string

const (
	TierCheap     CostTier = "cheap"
	TierRisky     CostTier = "risky"
	TierExpensive CostTier = "expensive"
)

const bytesPerGiB = 1 << 30

// ScanEstimateSettings holds the thresholds that map a scan to a CostTier.
// Below the cheap limit is cheap, above the expensive limit is expensive,
// anything between is risky.
type ScanEstimateSettings struct {
	PartitionsCheapBelow, PartitionsExpensiveAbove uint64
	GiBCheapBelow, GiBExpensiveAbove               float64
}

func DefaultScanEstimateSettings() ScanEstimateSettings {
	return ScanEstimateSettings{
		PartitionsCheapBelow:     100,
		PartitionsExpensiveAbove: 1000,
		GiBCheapBelow:            2,
		GiBExpensiveAbove:        10,
	}
}

// Rate returns the worse of the partition tier and the bytes tier.
func (settings ScanEstimateSettings) Rate(partitions, bytes uint64) CostTier {
	partitionTier := TierRisky
	switch {
	case partitions < settings.PartitionsCheapBelow:
		partitionTier = TierCheap
	case partitions > settings.PartitionsExpensiveAbove:
		partitionTier = TierExpensive
	}

	bytesTier := TierRisky
	switch scanned := float64(bytes); {
	case scanned < settings.GiBCheapBelow*bytesPerGiB:
		bytesTier = TierCheap
	case scanned > settings.GiBExpensiveAbove*bytesPerGiB:
		bytesTier = TierExpensive
	}

	if partitionTier == TierExpensive || bytesTier == TierExpensive {
		return TierExpensive
	}
	if partitionTier == TierRisky || bytesTier == TierRisky {
		return TierRisky
	}
	return TierCheap
}

// EstimateResult is the scan estimate returned to the query editor.
type EstimateResult struct {
	Skipped       bool     `json:"skipped,omitempty"`
	Unavailable   string   `json:"unavailable,omitempty"`
	Rows          uint64   `json:"rows"`
	Partitions    uint64   `json:"partitions"`
	Bytes         uint64   `json:"bytes"`
	WholeTable    bool     `json:"wholeTable,omitempty"`
	Tier          CostTier `json:"tier,omitempty"`
	MaxPartitions uint64   `json:"maxPartitions,omitempty"` // set only when Partitions exceeds it
}

// parseScanEstimateSettings reads jsonData.scanEstimate. It never fails: a
// missing or malformed value, or a pair whose cheap limit is not below its
// expensive limit, falls back to that pair's defaults.
func parseScanEstimateSettings(raw any) ScanEstimateSettings {
	settings := DefaultScanEstimateSettings()
	fields, ok := raw.(map[string]any)
	if !ok {
		if raw != nil {
			log.DefaultLogger.Warn("scanEstimate ignored: want an object")
		}
		return settings
	}

	partitionsCheap, cheapOk := readThreshold(fields, "partitionsCheapBelow", true)
	partitionsExpensive, expensiveOk := readThreshold(fields, "partitionsExpensiveAbove", true)
	if cheapOk && expensiveOk && partitionsCheap < partitionsExpensive {
		settings.PartitionsCheapBelow = uint64(partitionsCheap)
		settings.PartitionsExpensiveAbove = uint64(partitionsExpensive)
	} else if fields["partitionsCheapBelow"] != nil || fields["partitionsExpensiveAbove"] != nil {
		log.DefaultLogger.Warn("scanEstimate partition thresholds ignored: want whole numbers with cheap below expensive")
	}

	gibCheap, cheapOk := readThreshold(fields, "gibCheapBelow", false)
	gibExpensive, expensiveOk := readThreshold(fields, "gibExpensiveAbove", false)
	if cheapOk && expensiveOk && gibCheap < gibExpensive {
		settings.GiBCheapBelow = gibCheap
		settings.GiBExpensiveAbove = gibExpensive
	} else if fields["gibCheapBelow"] != nil || fields["gibExpensiveAbove"] != nil {
		log.DefaultLogger.Warn("scanEstimate GiB thresholds ignored: want non-negative numbers with cheap below expensive")
	}

	return settings
}

// readThreshold reads a non-negative finite number, also accepting numeric
// text. A missing or invalid value reports false.
func readThreshold(fields map[string]any, key string, wholeNumber bool) (float64, bool) {
	var value float64
	switch typed := fields[key].(type) {
	case float64:
		value = typed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, false
		}
		value = parsed
	default:
		return 0, false
	}
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	if wholeNumber && (value != math.Trunc(value) || value >= math.MaxUint64) {
		return 0, false
	}
	return value, true
}
