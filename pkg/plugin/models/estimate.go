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

	return worse(partitionTier, bytesTier)
}

var tierRank = map[CostTier]int{TierCheap: 0, TierRisky: 1, TierExpensive: 2}

func worse(first, second CostTier) CostTier {
	if tierRank[second] > tierRank[first] {
		return second
	}
	return first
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

	if cheap, expensive, ok := readPair(fields, "partitionsCheapBelow", "partitionsExpensiveAbove", true,
		"scanEstimate partition thresholds ignored: want whole numbers with cheap below expensive"); ok {
		settings.PartitionsCheapBelow = uint64(cheap)
		settings.PartitionsExpensiveAbove = uint64(expensive)
	}
	if cheap, expensive, ok := readPair(fields, "gibCheapBelow", "gibExpensiveAbove", false,
		"scanEstimate GiB thresholds ignored: want non-negative numbers with cheap below expensive"); ok {
		settings.GiBCheapBelow = cheap
		settings.GiBExpensiveAbove = expensive
	}
	return settings
}

// readPair reads a cheap and an expensive threshold, cheap below expensive. A
// pair that is set but invalid logs ignoredWarning and reports false.
func readPair(fields map[string]any, cheapKey, expensiveKey string, wholeNumber bool, ignoredWarning string) (cheap, expensive float64, ok bool) {
	cheap, cheapOk := readThreshold(fields, cheapKey, wholeNumber)
	expensive, expensiveOk := readThreshold(fields, expensiveKey, wholeNumber)
	if cheapOk && expensiveOk && cheap < expensive {
		return cheap, expensive, true
	}
	if fields[cheapKey] != nil || fields[expensiveKey] != nil {
		log.DefaultLogger.Warn(ignoredWarning)
	}
	return 0, 0, false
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
