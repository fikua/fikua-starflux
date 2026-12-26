package bench

import (
	"fmt"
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
	limits, err := LoadLimits("../../testdata/limits.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(limits) != len(metricNames) || limits[FotoDifMatched] != 104 {
		t.Errorf("limits = %v, want the %d known metrics and %s = 104", limits, len(metricNames), FotoDifMatched)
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
		mag += 7 + 0.1*h // a tilted night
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

func TestDecodeLimits_rejectsSilentRelaxations(t *testing.T) {
	for _, bad := range []string{`{"a": null}`, `{"a": 1, "a": 2}`, `{"a": "1"}`, `{"a": {}}`, `[]`, `null`, ``, `{"a": 1`, `{"a": 1} {}`} {
		if got, err := decodeLimits([]byte(bad)); err == nil {
			t.Errorf("decodeLimits(%s) = %v, want an error", bad, got)
		}
	}
}

// writeFITS writes a minimal valid 2x2 image. date may be empty.
func writeFITS(t *testing.T, path, date string) {
	t.Helper()
	cards := []string{"SIMPLE  =                    T", "BITPIX  =                   16", "NAXIS   =                    2",
		"NAXIS1  =                    2", "NAXIS2  =                    2"}
	if date != "" {
		cards = append(cards, "DATE-OBS= '"+date+"'")
	}
	header := ""
	for _, c := range append(cards, "END") {
		header += fmt.Sprintf("%-80s", c)
	}
	data := append([]byte(fmt.Sprintf("%-2880s", header)), make([]byte, 2880)...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSeries_acceptsOnlyACompleteDataset(t *testing.T) {
	const date = "2020-01-01T00:00:00"
	cases := []struct {
		name string
		want string // part of the error; "" for success
		add  func(dir string)
	}{
		{"complete", "", func(string) {}},
		{"one image more", "incomplete: 3", func(dir string) { writeFITS(t, filepath.Join(dir, "c.fits"), date) }},
		{"one image less", "incomplete: 1", func(dir string) { _ = os.Remove(filepath.Join(dir, "b.fits")) }},
		{"an unreadable extra file", "unreadable", func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "c.fits"), []byte("version https://git-lfs.github.com/spec/v1"), 0o600)
		}},
		{"an image without date", "no readable date", func(dir string) { writeFITS(t, filepath.Join(dir, "b.fits"), "") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFITS(t, filepath.Join(dir, "a.fits"), date)
			writeFITS(t, filepath.Join(dir, "b.fits"), date)
			c.add(dir)
			series, err := loadSeries(dir, 2)
			if c.want == "" {
				if err != nil || len(series) != 2 || !series[0].Included {
					t.Fatalf("loadSeries = %d images, %v; want 2 included images", len(series), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestEnoughMeasured(t *testing.T) {
	if err := enoughMeasured("x", 95, 100); err != nil {
		t.Errorf("95 of 100: %v, want no error", err)
	}
	if err := enoughMeasured("x", 94, 100); err == nil {
		t.Error("94 of 100: want an error, got nil")
	}
}

func TestWorst(t *testing.T) {
	if got := worst([]float64{1, 3, 2}); got != 3 {
		t.Errorf("worst = %v, want 3", got)
	}
	if got := worst([]float64{1, math.NaN(), 2}); !math.IsNaN(got) {
		t.Errorf("worst with a NaN = %v, want NaN", got)
	}
}

func TestReadFotoDif(t *testing.T) {
	points, err := readFotoDif("../../testdata/period-analysis/i2.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 104 || points[0] != (timeseries.Point{JD: 2455791.37489, DiffMag: 0.00985}) {
		t.Errorf("%d points, first %+v; want 104, starting at JD 2455791.37489 with 0.00985", len(points), points[0])
	}
	if _, err := readFotoDif("../../testdata/README.md"); err == nil {
		t.Error("a file without measurements: want an error, got nil")
	}
	if _, err := readFotoDif("missing.txt"); err == nil {
		t.Error("a missing file: want an error, got nil")
	}
}

func TestConstantStars_reportsLostStars(t *testing.T) {
	// The synthetic field has no stars at the benchmark's positions.
	series, _, _ := syntheticSeries(1)
	if _, err := constantStars(series[:10]); err == nil {
		t.Error("want an error when the stars cannot be measured, got nil")
	}
}
