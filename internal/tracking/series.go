package tracking

import (
	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
	"github.com/fikua/fikua-starflux/internal/timeseries"
)

// Outcome is what happened to one image of a series.
type Outcome struct {
	Image    *fits.Image
	Excluded bool  // the user excluded the image, so it was not attempted
	Err      error // why the image could not be measured; nil on success

	// RecoveredAfterGap is the number of skipped frames that a successful
	// re-acquisition bridged; 0 for an ordinary success.
	RecoveredAfterGap int

	// Target and Comps are the tracked positions after the attempt. After a
	// failure they show where the tracker was searching from.
	Target Star
	Comps  []Star
}

// SeriesResult is the outcome of measuring one target over a series.
type SeriesResult struct {
	Observations []timeseries.Observation
	Attempted    []*fits.Image // index-aligned with Observations
	Drift        []float64     // per-frame target displacement in pixels, index-aligned with Observations
	Outcomes     []Outcome     // one per image, in series order
}

// MeasureSeries measures target against the average of comps (by flux, see
// photometry.CombineComparisons) on every included image of series.
//
// Positions are followed frame to frame: the first image seeds from the
// marked position, and each following one from the last successfully
// measured position, which matches FotoDif's handling of small field drift.
// A jump larger than the configured tolerance, or any other photometry
// failure, marks that one image as failed in Outcomes and does not stop
// the series. An excluded image is not attempted and leaves the tracked
// positions unchanged.
func MeasureSeries(series []*fits.Image, target Star, comps []Star, cfg config.Config) SeriesResult {
	t := NewTracker(target, comps)
	t.cadenceJD = medianCadenceJD(series)

	var result SeriesResult
	for _, img := range series {
		if !img.Included {
			// Counted as a gap even though no measurement failed: the
			// tracked position is stale by one more frame either way.
			t.framesSinceSuccess++
			t.lastJD = img.JD
			result.Outcomes = append(result.Outcomes, Outcome{Image: img, Excluded: true})
			continue
		}
		obs, err := t.Measure(img, cfg)
		outcome := Outcome{Image: img, Err: err}
		outcome.Target, outcome.Comps = t.positions()
		if err != nil {
			t.framesSinceSuccess++
		} else {
			outcome.RecoveredAfterGap = t.lastReacquireGap
			t.lastReacquireGap = 0
			result.Observations = append(result.Observations, obs)
			result.Attempted = append(result.Attempted, img)
		}
		result.Outcomes = append(result.Outcomes, outcome)
	}
	result.Drift = t.targetDrift
	return result
}
