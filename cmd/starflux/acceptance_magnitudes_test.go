package main

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
	"github.com/fikua/fikua-starflux/internal/timeseries"
	"github.com/fikua/fikua-starflux/internal/ui"
)

// fikua/fikua-platform-assurance#48, "must never happen": an update changes
// the magnitudes that Starflux calculates and no test detects it.
//
// This test is here and not in acceptance/ because it follows the path of the
// Process button (measureSeries), which only this package can call.

// magnitudeTolerance is a thousandth of the last decimal that matters: the
// light curves of these stars scatter by 0.004 magnitudes or more, and an
// AAVSO report has three decimals. It only has to absorb the seven decimals of
// the values below: arm64 and amd64 give the same result to 15 decimals.
const magnitudeTolerance = 1e-6

const seriesLength = 108

// The images of the series whose magnitude is compared one by one.
var checkedImages = [4]int{0, 36, 72, 107}

// The magnitudes that Starflux 0.3.0 calculates with its default settings.
// They fix the present result; they do not say that it agrees with FotoDif
// (fikua-starflux#2). Change them only in a pull request that changes the
// measurement on purpose, never in an update of a dependency.
var measuredStars = []struct {
	x, y         float64    // where the observer marks the star in the first image
	differential [4]float64 // against the comparison stars, in checkedImages
	mean         float64    // of the differential magnitude, whole series
	dispersion   float64    // of the differential magnitude, whole series
	instrumental float64    // mean of the star alone: a change of scale shows here
}{
	{662, 463, [4]float64{-0.8937598, -0.8913572, -0.8894566, -0.8840846}, -0.8921914, 0.0041436, -14.6034413},
	{370, 373, [4]float64{-0.1476565, -0.1618347, -0.1552697, -0.1748257}, -0.1542142, 0.0048290, -13.8654641},
	{706, 189, [4]float64{0.1670730, 0.1557755, 0.1454667, 0.1797418}, 0.1531924, 0.0095739, -13.5580575},
	{242, 277, [4]float64{0.5729377, 0.5689067, 0.5628359, 0.5652910}, 0.5657833, 0.0057571, -13.1454666},
	{319, 120, [4]float64{0.6866350, 0.6688395, 0.6671518, 0.6579280}, 0.6731479, 0.0060350, -13.0381019},
	{449, 91, [4]float64{1.1977984, 1.2049896, 1.1826452, 1.1627620}, 1.1863284, 0.0074844, -12.5249215},
}

var comparisonStars = []ui.Star{
	{Name: "COMP-1", Role: ui.RoleComparison, X: 544, Y: 399},
	{Name: "COMP-2", Role: ui.RoleComparison, X: 512, Y: 331},
	{Name: "COMP-3", Role: ui.RoleComparison, X: 473, Y: 232},
}

func TestNever_AnUpdateChangesTheMagnitudesOfTheRealSeries(t *testing.T) {
	series := loadRealSeries(t)
	for _, want := range measuredStars {
		target := ui.Star{Name: "VAR-1", Role: ui.RoleTarget, X: want.x, Y: want.y}
		app := &appState{series: series, cfg: config.Default(), imageStatus: map[string]imageStatus{}}
		observations := app.measureSeries(target, comparisonStars).Observations
		points, _ := timeseries.SeriesWithObservations(observations)
		if len(points) != seriesLength {
			t.Errorf("star (%v, %v): %d images measured, want %d", want.x, want.y, len(points), seriesLength)
			continue
		}

		var mean, instrumental float64
		for i, point := range points {
			mean += point.DiffMag / seriesLength
			instrumental += timeseries.Magnitude(observations[i].Target.NetFlux) / seriesLength
		}
		check := func(what string, got, want float64) {
			t.Helper()
			// Written like this, NaN fails too.
			if !(math.Abs(got-want) <= magnitudeTolerance) {
				t.Errorf("star (%v, %v): %s = %.7f, want %.7f", target.X, target.Y, what, got, want)
			}
		}
		for i, image := range checkedImages {
			check("magnitude in "+filepath.Base(series[image].Path), points[image].DiffMag, want.differential[i])
		}
		check("mean magnitude", mean, want.mean)
		check("dispersion", timeseries.Dispersion(points), want.dispersion)
		check("mean instrumental magnitude", instrumental, want.instrumental)
	}
}

// loadRealSeries reads testdata/fits like the application does. Without the
// real images the test fails: skipping it would hide a change.
func loadRealSeries(t *testing.T) []*fits.Image {
	t.Helper()
	dir := filepath.Join("..", "..", "testdata", "fits")
	names, err := filepath.Glob(filepath.Join(dir, "*.fit"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.HasPrefix(data, []byte("version https://git-lfs")) {
			t.Fatalf("%s is a Git LFS pointer, not an image: run `git lfs pull` (in GitHub Actions, `lfs: true` in the checkout)", name)
		}
	}
	series, failed, err := fits.LoadDir(dir)
	if err != nil || len(failed) > 0 || len(series) != seriesLength {
		t.Fatalf("%d images read from %s, want %d; errors: %v %v", len(series), dir, seriesLength, err, failed)
	}
	for _, image := range series {
		image.Included = true
	}
	return series
}
