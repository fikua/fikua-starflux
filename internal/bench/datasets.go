package bench

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
	"github.com/fikua/fikua-starflux/internal/photometry"
	"github.com/fikua/fikua-starflux/internal/timeseries"
	"github.com/fikua/fikua-starflux/internal/tracking"
)

const (
	fotoDifFrames = 108
	hatP32Frames  = 142
)

// measure returns the light curve of target, using the app's own path.
func measure(series []*fits.Image, target tracking.Star, comps []tracking.Star, cfg config.Config) []timeseries.Point {
	result := tracking.MeasureSeries(series, target, comps, cfg)
	points, _ := timeseries.SeriesWithObservations(result.Observations)
	return points
}

// fotoDif compares the series of FotoDif's manual with i2.txt, the output
// of FotoDif 3.84 for the same images. The aperture is 3 px, which suits
// this faint star; FotoDif's own aperture and comparison stars are unknown.
func fotoDif(series []*fits.Image, referencePath string) ([]Metric, error) {
	reference, err := readFotoDif(referencePath)
	if err != nil {
		return nil, err
	}
	cfg := config.Default()
	cfg.Aperture.R = 3
	points := measure(series,
		tracking.Star{Name: "V2", X: 506, Y: 182},
		[]tracking.Star{{Name: "COMP", X: 382, Y: 229}}, cfg)

	diffs := differences(points, reference)
	center := median(diffs)
	sum := 0.0
	for _, d := range diffs {
		sum += math.Abs(d - center)
	}
	return []Metric{
		{Name: FotoDifMatched, Value: float64(len(diffs)), Minimum: true},
		{Name: FotoDifMeanAbsDiff, Value: sum / float64(len(diffs))},
	}, nil
}

// fotoDifTimeOffset is FotoDif's time minus the start of the exposure, in
// days: FotoDif writes heliocentric dates and Starflux the frame's start.
const fotoDifTimeOffset = 0.00676

// differences pairs each reference row with the measured point of the same
// frame and returns measured minus reference magnitudes.
func differences(points, reference []timeseries.Point) []float64 {
	const tolerance = 0.0005 // days; frames are 0.0023 days apart
	var diffs []float64
	for _, ref := range reference {
		for _, p := range points {
			if math.Abs(p.JD+fotoDifTimeOffset-ref.JD) < tolerance {
				diffs = append(diffs, p.DiffMag-ref.DiffMag)
				break
			}
		}
	}
	return diffs
}

// readFotoDif reads the date and magnitude columns of a FotoDif report.
func readFotoDif(path string) ([]timeseries.Point, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("bench: FotoDif reference: %w", err)
	}
	defer f.Close()

	var points []timeseries.Point
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		jd, jdErr := strconv.ParseFloat(fields[0], 64)
		mag, magErr := strconv.ParseFloat(fields[1], 64)
		if jdErr != nil || magErr != nil {
			continue // title, column names or program version
		}
		points = append(points, timeseries.Point{JD: jd, DiffMag: mag})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("bench: FotoDif reference %s: %w", path, err)
	}
	if len(points) == 0 {
		return nil, fmt.Errorf("bench: FotoDif reference %s has no measurements", path)
	}
	return points, nil
}

// constantStars measures the brightest stars of the FotoDif field against
// each other. Nearly all of them are constant, so the scatter of a typical
// one is the noise that Starflux adds.
func constantStars(series []*fits.Image) ([]Metric, error) {
	const (
		count  = 25
		margin = 60 // pixels; the field drifts up to 25 during the series
	)
	first := series[0]
	var stars []tracking.Star
	for _, d := range photometry.DetectStars(first, 0, 10, 8) {
		if d.X < margin || d.Y < margin || d.X > float64(first.W-margin) || d.Y > float64(first.H-margin) {
			continue
		}
		stars = append(stars, tracking.Star{Name: fmt.Sprintf("S%d", len(stars)+1), X: d.X, Y: d.Y})
		if len(stars) == count {
			break
		}
	}
	if len(stars) < count {
		return nil, fmt.Errorf("bench: constant stars: %d stars detected, want %d", len(stars), count)
	}

	// These are the settings the limit was set with. The app's default
	// centroid box and annulus give more scatter on this crowded field.
	cfg := config.Default()
	cfg.CentroidHalfWidth = 4
	cfg.Aperture = photometry.Aperture{R: 4, RIn: 12, ROut: 20}
	scatters := make([]float64, count)
	var wg sync.WaitGroup
	for i := range stars {
		wg.Go(func() {
			comps := append(append([]tracking.Star(nil), stars[:i]...), stars[i+1:]...)
			points := measure(series, stars[i], comps, cfg)
			scatters[i] = math.Inf(1) // a star lost for most of the series is not a quiet one
			if len(points) >= len(series)*9/10 {
				scatters[i] = robustScatter(magnitudes(points))
			}
		})
	}
	wg.Wait()
	return []Metric{{Name: ConstantMedianScatter, Value: median(scatters)}}, nil
}

func magnitudes(points []timeseries.Point) []float64 {
	mags := make([]float64, len(points))
	for i, p := range points {
		mags[i] = p.DiffMag
	}
	return mags
}

// hatP32 measures the transit of HAT-P-32 b of 2017-12-20 in the EXOTIC
// sample data, with the app's default configuration.
func hatP32(dir string) ([]Metric, error) {
	series, err := loadSeries(dir, hatP32Frames)
	if err != nil {
		return nil, fmt.Errorf("%w (run scripts/fetch-testdata.sh)", err)
	}
	points := measure(series,
		tracking.Star{Name: "HAT-P-32", X: 424, Y: 286},
		[]tracking.Star{{Name: "C1", X: 465, Y: 183}, {Name: "C2", X: 512, Y: 263}},
		config.Default())

	// Hartman et al. 2011 (ApJ 742, 59): ephemeris, duration and Rp/Rs.
	const (
		epoch         = 2454420.44637
		period        = 2.150008
		durationHours = 3.12
		radiusRatio   = 0.1508
		halfExposure  = 30.0 / 86400
	)
	// The barycentric correction (under 9 minutes) is left out: the depth
	// only uses points well inside and well outside the transit.
	depth := transitDepth(points, durationHours, func(jd float64) float64 {
		phase := (jd + halfExposure - epoch) / period
		return (phase - math.Round(phase)) * period * 24
	})
	published := -2.5 * math.Log10(1-radiusRatio*radiusRatio)
	return []Metric{{Name: HATP32DepthError, Value: math.Abs(depth - published)}}, nil
}

// transitDepth is the median magnitude inside a transit minus the median
// outside. hoursFromCenter gives a point's distance to mid-transit. Points
// near ingress and egress are on the slope and are not used.
func transitDepth(points []timeseries.Point, durationHours float64, hoursFromCenter func(jd float64) float64) float64 {
	const (
		insideHalves  = 0.7 // of half the duration
		outsideHalves = 1.1
	)
	var inside, outside []float64
	for _, p := range points {
		switch h := math.Abs(hoursFromCenter(p.JD)); {
		case h < insideHalves*durationHours/2:
			inside = append(inside, p.DiffMag)
		case h > outsideHalves*durationHours/2:
			outside = append(outside, p.DiffMag)
		}
	}
	return median(inside) - median(outside)
}
