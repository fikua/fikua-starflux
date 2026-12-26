package bench

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fikua/fikua-starflux/internal/timeseries"
)

func TestMetricPass(t *testing.T) {
	cases := []struct {
		metric Metric
		limit  float64
		want   bool
	}{
		{Metric{Value: 0.010}, 0.010, true},
		{Metric{Value: 0.011}, 0.010, false},
		{Metric{Value: math.NaN()}, 0.010, false},
		{Metric{Value: math.Inf(1)}, 0.010, false},
		{Metric{Value: 104, Minimum: true}, 104, true},
		{Metric{Value: 103, Minimum: true}, 104, false},
		{Metric{Value: math.NaN(), Minimum: true}, 104, false},
	}
	for _, c := range cases {
		if got := c.metric.Pass(c.limit); got != c.want {
			t.Errorf("%+v.Pass(%v) = %v, want %v", c.metric, c.limit, got, c.want)
		}
	}
}

func TestLoadLimits_rejectsMissingAndUnknownMetrics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	if err := os.WriteFile(path, []byte(`{"fotodif.matched": 104, "fotodif.typo": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadLimits(path)
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	for _, want := range []string{SyntheticDepthError, "fotodif.typo"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
}

func TestLoadLimits_acceptsTheRepositoryFile(t *testing.T) {
	if _, err := LoadLimits("../../testdata/limits.json"); err != nil {
		t.Fatal(err)
	}
}

func TestRun_missingDataIsAnError(t *testing.T) {
	metrics, err := Run(t.TempDir())
	if err == nil {
		t.Fatal("expected an error for missing datasets, got nil")
	}
	for _, want := range []string{"fits", "hatp32"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name the %s dataset", err, want)
		}
	}
	if len(metrics) != 1 || metrics[0].Name != SyntheticDepthError {
		t.Errorf("metrics = %v, want only the synthetic one, which needs no files", metrics)
	}
}

func TestDifferences_pairsByTime(t *testing.T) {
	points := []timeseries.Point{{JD: 10, DiffMag: 1}, {JD: 10.0023, DiffMag: 2}}
	reference := []timeseries.Point{{JD: 10.0023 + fotoDifTimeOffset, DiffMag: 1.5}, {JD: 11, DiffMag: 9}}
	got := differences(points, reference)
	if len(got) != 1 || got[0] != 0.5 {
		t.Errorf("differences = %v, want [0.5]", got)
	}
}

func TestTransitDepth_ignoresTheSlopes(t *testing.T) {
	var points []timeseries.Point
	for h := -3.0; h <= 3; h += 0.05 {
		mag := 0.0
		switch a := math.Abs(h); {
		case a < 0.75:
			mag = 0.02
		case a < 1.05:
			mag = 0.5 // on the slope: must not count on either side
		}
		points = append(points, timeseries.Point{JD: h / 24, DiffMag: mag})
	}
	got := transitDepth(points, 2, func(jd float64) float64 { return jd * 24 })
	if math.Abs(got-0.02) > 1e-9 {
		t.Errorf("transitDepth = %v, want 0.02", got)
	}
}

func TestSyntheticTransit_isRepeatable(t *testing.T) {
	first, err := syntheticTransit()
	if err != nil {
		t.Fatal(err)
	}
	second, _ := syntheticTransit()
	if first[0] != second[0] {
		t.Errorf("two runs differ: %v and %v", first[0], second[0])
	}
	if !first[0].Pass(0.002) {
		t.Errorf("depth error = %v mag, want at most 0.002", first[0].Value)
	}
}
