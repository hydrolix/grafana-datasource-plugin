package models

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScanEstimateSettings_Rate(t *testing.T) {
	settings := DefaultScanEstimateSettings()
	tests := []struct {
		name       string
		partitions uint64
		bytes      uint64
		want       CostTier
	}{
		{"partitions just below cheap limit", 99, 0, TierCheap},
		{"partitions at cheap limit", 100, 0, TierRisky},
		{"partitions at expensive limit", 1000, 0, TierRisky},
		{"partitions above expensive limit", 1001, 0, TierExpensive},
		{"bytes just below cheap limit", 0, 2<<30 - 1, TierCheap},
		{"bytes at cheap limit", 0, 2 << 30, TierRisky},
		{"bytes above expensive limit", 0, 10<<30 + 1, TierExpensive},
		{"worse dimension wins", 50, 11 << 30, TierExpensive},
		{"many partitions", 5000, 0, TierExpensive},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, settings.Rate(test.partitions, test.bytes))
		})
	}
}

func TestNewPluginSettings_ScanEstimate(t *testing.T) {
	parse := func(t *testing.T, scanEstimate any) PluginSettings {
		t.Helper()
		jsonData := map[string]any{"host": "localhost", "port": 80, "protocol": "native"}
		if scanEstimate != nil {
			jsonData["scanEstimate"] = scanEstimate
		}
		raw, err := json.Marshal(jsonData)
		require.NoError(t, err)
		settings, err := NewPluginSettings(context.Background(), backend.DataSourceInstanceSettings{JSONData: raw})
		require.NoError(t, err)
		return settings
	}
	defaults := DefaultScanEstimateSettings()

	t.Run("absent uses defaults", func(t *testing.T) {
		assert.Equal(t, defaults, parse(t, nil).ScanEstimate)
	})

	t.Run("full object is parsed", func(t *testing.T) {
		settings := parse(t, map[string]any{
			"enabled":                  true,
			"partitionsCheapBelow":     10,
			"partitionsExpensiveAbove": 20,
			"gibCheapBelow":            0.5,
			"gibExpensiveAbove":        3,
		})
		assert.Equal(t, ScanEstimateSettings{
			PartitionsCheapBelow: 10, PartitionsExpensiveAbove: 20,
			GiBCheapBelow: 0.5, GiBExpensiveAbove: 3,
		}, settings.ScanEstimate)
	})

	t.Run("numeric strings are accepted", func(t *testing.T) {
		settings := parse(t, map[string]any{"partitionsCheapBelow": "10", "partitionsExpensiveAbove": "20", "gibCheapBelow": "1.5", "gibExpensiveAbove": "4"})
		assert.Equal(t, ScanEstimateSettings{
			PartitionsCheapBelow: 10, PartitionsExpensiveAbove: 20,
			GiBCheapBelow: 1.5, GiBExpensiveAbove: 4,
		}, settings.ScanEstimate)
	})

	t.Run("unparseable value resets only its pair", func(t *testing.T) {
		settings := parse(t, map[string]any{
			"partitionsCheapBelow":     "abc",
			"partitionsExpensiveAbove": 20,
			"gibCheapBelow":            1,
			"gibExpensiveAbove":        5,
		})
		assert.Equal(t, defaults.PartitionsCheapBelow, settings.ScanEstimate.PartitionsCheapBelow)
		assert.Equal(t, defaults.PartitionsExpensiveAbove, settings.ScanEstimate.PartitionsExpensiveAbove)
		assert.Equal(t, 1.0, settings.ScanEstimate.GiBCheapBelow)
		assert.Equal(t, 5.0, settings.ScanEstimate.GiBExpensiveAbove)
	})

	t.Run("cheap at or above expensive resets that pair", func(t *testing.T) {
		settings := parse(t, map[string]any{
			"partitionsCheapBelow":     500,
			"partitionsExpensiveAbove": 500,
			"gibCheapBelow":            1,
			"gibExpensiveAbove":        5,
		})
		assert.Equal(t, defaults.PartitionsCheapBelow, settings.ScanEstimate.PartitionsCheapBelow)
		assert.Equal(t, defaults.PartitionsExpensiveAbove, settings.ScanEstimate.PartitionsExpensiveAbove)
		assert.Equal(t, 1.0, settings.ScanEstimate.GiBCheapBelow)
	})

	t.Run("out-of-range partition value resets that pair", func(t *testing.T) {
		settings := parse(t, map[string]any{"partitionsCheapBelow": 10, "partitionsExpensiveAbove": 1e30})
		assert.Equal(t, defaults.PartitionsCheapBelow, settings.ScanEstimate.PartitionsCheapBelow)
		assert.Equal(t, defaults.PartitionsExpensiveAbove, settings.ScanEstimate.PartitionsExpensiveAbove)
	})

	t.Run("negative gib resets that pair", func(t *testing.T) {
		settings := parse(t, map[string]any{"gibCheapBelow": -1, "gibExpensiveAbove": 5})
		assert.Equal(t, defaults.GiBCheapBelow, settings.ScanEstimate.GiBCheapBelow)
		assert.Equal(t, defaults.GiBExpensiveAbove, settings.ScanEstimate.GiBExpensiveAbove)
	})

	t.Run("non-object uses defaults", func(t *testing.T) {
		assert.Equal(t, defaults, parse(t, "on").ScanEstimate)
	})
}
