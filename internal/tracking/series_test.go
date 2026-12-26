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
