package tracking

import (
	"testing"

	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
)

func TestMeasureSeries_recordsEveryOutcome(t *testing.T) {
	frame := func(included, withComp bool, jd float64) *fits.Image {
		img := newTestImage(100, 100, 100)
		addGaussianStarSignal(img, 30, 30, 5000, 1.5)
		if withComp {
			addGaussianStarSignal(img, 70, 70, 5000, 1.5)
		}
		img.Included, img.JD = included, jd
		return img
	}
	series := []*fits.Image{frame(true, true, 1), frame(false, true, 2), frame(true, false, 3), frame(true, true, 4)}

	got := MeasureSeries(series, Star{Name: "T", X: 30, Y: 30}, []Star{{Name: "C", X: 70, Y: 70}}, config.Default())

	if len(got.Outcomes) != 4 {
		t.Fatalf("%d outcomes, want one per image (4)", len(got.Outcomes))
	}
	if !got.Outcomes[1].Excluded || got.Outcomes[2].Err == nil || got.Outcomes[0].Err != nil || got.Outcomes[3].Err != nil {
		t.Errorf("outcomes = %+v, want ok, excluded, failed, ok", got.Outcomes)
	}
	if len(got.Observations) != 2 || len(got.Drift) != 2 || len(got.Attempted) != 2 {
		t.Fatalf("observations, drift, attempted = %d, %d, %d; want 2 each", len(got.Observations), len(got.Drift), len(got.Attempted))
	}
	if got.Attempted[1] != series[3] || got.Observations[1].JD != 4 {
		t.Error("the second observation must come from the fourth image")
	}
	if c := got.Outcomes[3].Comps; len(c) != 1 || c[0].Name != "C" {
		t.Errorf("tracked comparison stars = %+v, want C", c)
	}
}

// A field that jumps while frames are being lost must be found again. The
// allowed jump grows with the number of frames lost, so this also proves
// that both failed and excluded frames are counted.
func TestMeasureSeries_recoversAfterAGap(t *testing.T) {
	frame := func(shift float64, included, withComp bool, jd float64) *fits.Image {
		img := newTestImage(160, 160, 100)
		addGaussianStarSignal(img, 60+shift, 60, 5000, 1.5)
		if withComp {
			addGaussianStarSignal(img, 110+shift, 110, 5000, 1.5)
		}
		img.Included, img.JD = included, jd
		return img
	}
	cfg := config.Default()
	cfg.CentroidHalfWidth = 3 // smaller than the jump: only a re-acquisition can find the stars
	target, comps := Star{Name: "T", X: 60, Y: 60}, []Star{{Name: "C", X: 110, Y: 110}}

	for name, gap := range map[string][]*fits.Image{
		"excluded": {frame(0, false, true, 0), frame(0, false, true, 0)},
		"failed":   {frame(0, true, false, 0), frame(0, true, false, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			series := append([]*fits.Image{frame(0, true, true, 0)}, gap...)
			series = append(series, frame(9, true, true, 0), frame(9, true, true, 0))

			got := MeasureSeries(series, target, comps, cfg)

			back, after := got.Outcomes[3], got.Outcomes[4]
			if back.Err != nil || back.RecoveredAfterGap != 2 {
				t.Fatalf("first frame after the gap: err %v, RecoveredAfterGap %d; want no error and 2", back.Err, back.RecoveredAfterGap)
			}
			if d := back.Target.X - 69; d < -0.1 || d > 0.1 {
				t.Errorf("target tracked at x = %.2f, want 69: positions must be the ones after the frame", back.Target.X)
			}
			if after.Err != nil || after.RecoveredAfterGap != 0 {
				t.Errorf("next frame: err %v, RecoveredAfterGap %d; want an ordinary success", after.Err, after.RecoveredAfterGap)
			}
		})
	}
}
