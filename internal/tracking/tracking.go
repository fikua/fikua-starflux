// Package tracking follows a target and its comparison stars through an
// image series and measures them on every frame. It has no user-interface
// dependency, so the desktop app and cmd/photobench share the same code.
package tracking

import (
	"fmt"
	"math"
	"sort"

	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
	"github.com/fikua/fikua-starflux/internal/photometry"
	"github.com/fikua/fikua-starflux/internal/timeseries"
)

// toleranceLevelToPixels maps FotoDif's 1 (most relaxed) .. 9 (most strict)
// tolerance scale to a maximum allowed centroid displacement between
// consecutive frames, in pixels. Level 9 anchors to FotoDif's one
// documented figure (its "radio de seguimiento automático" of 2px); level 1
// is a permissive end with no direct FotoDif source.
func toleranceLevelToPixels(level int) float64 {
	const strictPx, relaxedPx = 2.0, 5.0
	t := float64(level-9) / float64(1-9) // 0 at level 9, 1 at level 1
	return strictPx + t*(relaxedPx-strictPx)
}

// Star is one star to follow through a series: its name and its position,
// in pixels, on the first image.
type Star struct {
	Name string
	X, Y float64
}

// Measure measures the target and the combined comparison flux on one
// image from the tracker's current positions, and advances them on
// success. A Tracker is long-lived on purpose: watch-folder mode feeds it
// one new image at a time.
func (t *Tracker) Measure(img *fits.Image, cfg config.Config) (timeseries.Observation, error) {
	targetRes, compResults, drift, err := t.measureFrame(img, cfg)
	if err != nil {
		return timeseries.Observation{}, err
	}
	combinedComp, err := photometry.CombineComparisons(compResults)
	if err != nil {
		return timeseries.Observation{}, err
	}
	t.targetDrift = append(t.targetDrift, drift)
	return timeseries.Observation{JD: img.JD, Target: targetRes, Comp: combinedComp}, nil
}

// Tracker holds each star's current tracked position for one
// MeasureSeries run, seeded from the stars' manually marked positions and
// updated to each frame's refined centroid as the series is measured.
type Tracker struct {
	targetName       string
	targetX, targetY float64
	targetFlux       float64   // most recently accepted NetFlux for the target; 0 until first success
	targetDrift      []float64 // per-frame photometry.Distance(prev, new) for the target, one entry per successfully measured frame

	compNames []string
	compX     []float64
	compY     []float64
	compFlux  []float64 // most recently accepted NetFlux per comparison star; 0 until first success

	// framesSinceSuccess counts every skipped attempt (excluded or
	// errored) since the tracked position was last advanced; reset to 0
	// on any success, whether ordinary or via reacquireStar. Gates
	// whether a tolerance failure gets a fallback re-acquisition attempt:
	// a failure with framesSinceSuccess == 0 (two back-to-back attempted
	// frames) isn't explained by seed staleness, so it's reported exactly
	// as before with no fallback.
	framesSinceSuccess int
	// lastReacquireGap records the gap size a successful reacquisition
	// just bridged, purely for Series-inspector display; 0 after an
	// ordinary first-attempt success.
	lastReacquireGap int

	// lastJD is the Julian Date of the most recently attempted image
	// (included and measured, whether it succeeded or failed) — 0 before
	// the first frame. Used with cadenceJD to detect a missing-file gap
	// in the series (e.g. v_032.fit then v_034.fit with no v_033.fit on
	// disk): unlike an excluded image, a missing file leaves no trace in
	// the series for framesSinceSuccess to count, so the frame-index-based
	// gap tracking alone would treat it as an ordinary single-frame step
	// and under-tolerate the correspondingly larger real-world
	// displacement.
	lastJD float64
	// cadenceJD is the series' typical (median) time interval between
	// consecutive images, computed once up front by medianCadenceJD. 0 if
	// it couldn't be determined (fewer than 2 images with usable JDs),
	// in which case JD-based gap detection is skipped entirely.
	cadenceJD float64
}

// NewTracker returns a tracker that starts at the stars' marked positions.
func NewTracker(target Star, comps []Star) *Tracker {
	t := &Tracker{
		targetName: target.Name,
		targetX:    target.X,
		targetY:    target.Y,
		compNames:  make([]string, len(comps)),
		compX:      make([]float64, len(comps)),
		compY:      make([]float64, len(comps)),
		compFlux:   make([]float64, len(comps)),
	}
	for i, c := range comps {
		t.compNames[i] = c.Name
		t.compX[i] = c.X
		t.compY[i] = c.Y
	}
	return t
}

// medianCadenceJD returns the median JD gap between consecutive images in
// series (assumed already in acquisition order), as the series' typical
// single-frame interval — used to detect when a frame-to-frame JD gap is
// actually several intervals wide (e.g. a missing file on disk) rather
// than one. Returns 0 if fewer than 2 images have a usable (non-zero) JD,
// in which case callers should skip JD-based gap detection entirely.
func medianCadenceJD(series []*fits.Image) float64 {
	var gaps []float64
	for i := 1; i < len(series); i++ {
		prev, cur := series[i-1].JD, series[i].JD
		if prev <= 0 || cur <= 0 || cur <= prev {
			continue
		}
		gaps = append(gaps, cur-prev)
	}
	if len(gaps) == 0 {
		return 0
	}
	sort.Float64s(gaps)
	return gaps[len(gaps)/2]
}

// jdCadenceGap returns how many typical frame intervals elapsed between
// lastJD and currentJD, rounded to the nearest whole interval and floored
// at 1 — e.g. 1 for an ordinary consecutive frame, 2 if one frame's worth
// of time was skipped (such as a missing file between two present ones),
// and so on. Returns 1 (no adjustment) whenever gap detection isn't
// possible: no prior frame yet (lastJD == 0), no usable cadence, or a
// non-positive/unreasonable elapsed time.
func jdCadenceGap(lastJD, currentJD, cadenceJD float64) int {
	if lastJD <= 0 || currentJD <= 0 || cadenceJD <= 0 || currentJD <= lastJD {
		return 1
	}
	intervals := int(math.Round((currentJD - lastJD) / cadenceJD))
	if intervals < 1 {
		return 1
	}
	return intervals
}

// fieldShiftSearchHalfWidth bounds how far detectFieldShift looks for a
// shared displacement, in pixels each direction — generous enough to
// cover a deliberate telescope recentering (tens of pixels), but bounded
// so the scan stays cheap and doesn't match across an entire large image.
// fieldShiftBinPx is the bucket size candidate displacement vectors are
// rounded to before voting, coarse enough that independently-noisy
// per-star centroids on a genuinely shared shift still land in the same
// bucket, but fine enough not to conflate two genuinely different shifts.
// fieldShiftMatchRadiusPx is how close a shifted tracked position must
// land to a real detection to count as matching it, when scoring the
// winning bucket's vector against every tracked star (not just the ones
// that happened to generate votes for it).
// fieldShiftMinMatchFraction is the minimum fraction of tracked stars
// that must match under the winning vector for it to be accepted as a
// real field shift, guarding against a coincidental small-cluster
// agreement in a crowded field being mistaken for the whole group moving
// together.
const (
	fieldShiftSearchHalfWidth  = 60.0
	fieldShiftBinPx            = 4.0
	fieldShiftMatchRadiusPx    = 3.0
	fieldShiftMinMatchFraction = 0.5
)

// detectFieldShift looks for one displacement vector (dx, dy) that
// explains most of names' tracked stars moving together between the
// tracker's last-known positions (lastX, lastY) and img — the signature
// of the observer recentering or re-slewing the telescope between
// exposures, rather than each star independently drifting.
//
// A per-star "closest candidate within range" vote (tried first, and
// simpler) does NOT work in a crowded field: with hundreds of faint
// detections scattered throughout the search radius, each tracked star's
// single closest candidate is essentially a random nearby star, not
// necessarily the one it actually shifted to — the resulting per-star
// vectors are mostly noise with no shared vector to vote for, even when a
// real uniform shift exists (confirmed against this exact reported case:
// 873 candidates within 60px of each tracked star made every "nearest
// neighbor" a false match).
//
// Instead, this generates displacement HYPOTHESES from every (tracked
// star, nearby candidate) pair — not just the single closest one — since
// the true shift vector is guaranteed to be among these pairs' vectors
// for at least the stars it actually explains. Each hypothesis is
// rounded into a coarse bucket (fieldShiftBinPx) and buckets are ranked
// by how many DISTINCT tracked stars contributed a hypothesis to them
// (one vote per star, so one crowded star can't stuff a bucket). The
// winning bucket's mean vector is then scored for real: apply it to
// EVERY tracked star (not just the ones that voted for this bucket) and
// count how many land within fieldShiftMatchRadiusPx of an actual
// detection. Only a vector that explains at least
// fieldShiftMinMatchFraction of all tracked stars this way is accepted.
func detectFieldShift(img *fits.Image, names []string, lastX, lastY []float64, cfg config.Config) (dx, dy float64, ok bool) {
	if len(names) == 0 {
		return 0, 0, false
	}
	candidates := photometry.DetectStars(img, reacquireMinCounts, 1, photometry.DefaultSigmaMultiplier)
	if len(candidates) == 0 {
		return 0, 0, false
	}

	type bucket struct {
		sumDX, sumDY float64
		n            int
		starsSeen    map[int]bool
	}
	buckets := map[[2]int]*bucket{}
	for i := range names {
		seenInStar := map[[2]int]bool{}
		for ci := range candidates {
			c := &candidates[ci]
			ddx := c.X - lastX[i]
			ddy := c.Y - lastY[i]
			if math.Hypot(ddx, ddy) > fieldShiftSearchHalfWidth {
				continue
			}
			key := [2]int{int(math.Round(ddx / fieldShiftBinPx)), int(math.Round(ddy / fieldShiftBinPx))}
			if seenInStar[key] {
				continue // this star already voted for this bucket via a closer candidate
			}
			seenInStar[key] = true
			b, exists := buckets[key]
			if !exists {
				b = &bucket{starsSeen: map[int]bool{}}
				buckets[key] = b
			}
			b.sumDX += ddx
			b.sumDY += ddy
			b.n++
			b.starsSeen[i] = true
		}
	}

	// Ties are common with few stars, and map order is random: without a
	// fixed rule the same images gave a different light curve on every run.
	// The smaller shift is the more likely one; the key settles the rest.
	keys := make([][2]int, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if va, vb := len(buckets[a].starsSeen), len(buckets[b].starsSeen); va != vb {
			return va > vb
		}
		if da, db := a[0]*a[0]+a[1]*a[1], b[0]*b[0]+b[1]*b[1]; da != db {
			return da < db
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		return a[1] < b[1]
	})
	var winner *bucket
	if len(keys) > 0 {
		winner = buckets[keys[0]]
	}
	if winner == nil || winner.n == 0 {
		return 0, 0, false
	}
	candidateDX := winner.sumDX / float64(winner.n)
	candidateDY := winner.sumDY / float64(winner.n)

	matches := 0
	for i := range names {
		px, py := lastX[i]+candidateDX, lastY[i]+candidateDY
		for ci := range candidates {
			if photometry.Distance(px, py, candidates[ci].X, candidates[ci].Y) <= fieldShiftMatchRadiusPx {
				matches++
				break
			}
		}
	}
	if float64(matches) < fieldShiftMinMatchFraction*float64(len(names)) {
		return 0, 0, false
	}
	return candidateDX, candidateDY, true
}

// positions returns every star where the tracker currently holds it.
func (t *Tracker) positions() (target Star, comps []Star) {
	comps = make([]Star, len(t.compNames))
	for i, name := range t.compNames {
		comps[i] = Star{Name: name, X: t.compX[i], Y: t.compY[i]}
	}
	return Star{Name: t.targetName, X: t.targetX, Y: t.targetY}, comps
}

// patternToleranceMultiplier scales toleranceLevelToPixels to get the max
// allowed deviation between one star's own frame-to-frame displacement and
// the group's consensus displacement (photometry.MedianDisplacement).
//
// This is TIGHTER than the per-star tolerance (< 1), not looser — by
// design: a star's own tolerance check compares its new position against
// its own single, possibly-noisy last position, but the pattern check
// compares against the consensus of several independently-tracked stars,
// a materially more precise reference. A looser (>1) multiplier would be
// nearly unable to catch the failure mode this check exists for: by the
// triangle inequality, a star that passes its OWN tolerance (moved at
// most maxJump from its last position) can only deviate from a
// near-stationary group consensus by at most ~maxJump — so a multiplier
// >= 1 would only ever trigger when the rest of the group is ALSO moving
// by more than a full maxJump, i.e. only during large, obvious drift,
// exactly the case that does NOT need this check (ordinary tolerance
// already handles it). The reported real-world failure is the opposite:
// small, unremarkable individual displacements, with one star pointed in
// a different direction than everyone else — a tighter threshold is what
// makes that catchable.
const patternToleranceMultiplier = 0.6

// trackedStarMeasurement is one star's outcome from a single independent
// measurement attempt within measureFrame: its measured Result, its
// displacement from its previous tracked position, and whether it passed
// its own per-star tolerance check (see measureFrame for how this feeds
// the group consistency check).
type trackedStarMeasurement struct {
	name               string
	lastX              float64 // this star's tracked position BEFORE this frame
	lastY              float64
	res                photometry.Result
	disp               photometry.Displacement
	withinOwnTolerance bool
}

// measureFrame measures the target and every comparison star for one
// image. Each star is first measured independently (ordinary per-star
// tolerance + reacquire); every star that passes its own check then has
// its displacement cross-checked against
// the group's consensus displacement (photometry.MedianDisplacement) —
// this catches a star that has quietly locked onto the wrong, but real
// and nearby, star: a wrong lock still produces a small, "normal-looking"
// frame-to-frame delta that would pass ordinary per-star tolerance, but
// disagrees with how every OTHER tracked star moved this frame, since
// real field drift (imperfect mount tracking) shifts the whole frame by
// approximately one common vector. A star disagreeing with the consensus
// by more than patternToleranceMultiplier*maxJump gets one more
// reacquireStar attempt, this time seeded at the CONSENSUS-predicted
// position (its own last position plus the consensus displacement)
// instead of its own possibly-wrong measurement, since the consensus is a
// better estimate of where it should actually be this frame. A star that
// still can't produce a consistent candidate fails the whole frame, with
// an error naming the pattern mismatch distinctly from an ordinary
// tolerance failure.
//
// The returned drift distance is the target's own displacement, NOT yet
// appended to t.targetDrift — the caller (Measure) only commits
// it once the whole frame (target AND comparisons) succeeds, since a
// later comparison-star failure means this frame contributes no
// observation at all, and an unconditionally appended drift entry would
// silently desync t.targetDrift from the eventual obs/attempted slices
// built in MeasureSeries (they're meant to stay index-aligned, per
// SeriesResult's doc comment).
func (t *Tracker) measureFrame(img *fits.Image, cfg config.Config) (targetRes photometry.Result, compResults []photometry.Result, targetDrift float64, err error) {
	// cadenceGap counts how many typical frame intervals actually elapsed
	// since the last attempted image, per the images' own timestamps —
	// normally 1, but larger when a file is missing from the series on
	// disk (an interval framesSinceSuccess can't see, since a missing
	// file has no entry in the series to count at all). Scaling maxJump and
	// the reacquire search by this real elapsed time, not just by
	// skipped-attempt count, keeps tolerance matched to how far the star
	// could plausibly have actually moved.
	cadenceGap := jdCadenceGap(t.lastJD, img.JD, t.cadenceJD)
	t.lastJD = img.JD
	maxJump := toleranceLevelToPixels(cfg.ToleranceLevel) * float64(cadenceGap)

	names := make([]string, 0, 1+len(t.compNames))
	lastX := make([]float64, 0, 1+len(t.compNames))
	lastY := make([]float64, 0, 1+len(t.compNames))
	lastFlux := make([]float64, 0, 1+len(t.compNames))
	names = append(names, t.targetName)
	lastX = append(lastX, t.targetX)
	lastY = append(lastY, t.targetY)
	lastFlux = append(lastFlux, t.targetFlux)
	names = append(names, t.compNames...)
	lastX = append(lastX, t.compX...)
	lastY = append(lastY, t.compY...)
	lastFlux = append(lastFlux, t.compFlux...)

	measureAt := func(i int, x, y float64) (photometry.Result, error) {
		return photometry.Measure(img, int(x), int(y), cfg.CentroidHalfWidth, cfg.Aperture)
	}

	// attempt runs the ordinary per-star tolerance + group-pattern-consensus
	// pass seeded at seedX/seedY (searching from there, but still measuring
	// each star's displacement against its real lastX/lastY), and returns
	// the resolved measurements. It fails with patternMismatchErr set when
	// a star fails both its own tolerance AND the group consensus with no
	// successful reacquisition — the signal measureFrame uses below to
	// retry once via detectFieldShift before giving up for real.
	attempt := func(seedX, seedY []float64) (result []trackedStarMeasurement, reacquired bool, patternMismatchErr error, hardErr error) {
		measurements := make([]trackedStarMeasurement, len(names))
		var reacquiredAny bool
		for i, name := range names {
			res, measureErr := measureAt(i, seedX[i], seedY[i])
			// A position that passes WithinTolerance is not, by itself,
			// proof the tracker still has the right star: a slow, gradual
			// drift toward a nearby patch of pure background produces a
			// small, individually-unremarkable frame-to-frame displacement
			// at every step, so it never trips WithinTolerance OR (with
			// few comparison stars — even just 1 — giving the group
			// consensus little discriminating power) the pattern check
			// either. A real reported case had exactly this: a bright
			// comparison star's tracked position quietly drifted onto an
			// empty patch over several frames, each step innocuous on its
			// own, until its NetFlux (dominated by background, since the
			// real star was no longer inside the aperture) went slightly
			// negative. Cross-checking flux catches this even when
			// position alone can't: a real star's flux is stable
			// frame-to-frame (that IS what's being measured), so a
			// separately-drifting flux alongside "fine" position is the
			// signature of tracking something other than the real star.
			fluxOK := lastFlux[i] <= 0 || fluxWithinTolerance(lastFlux[i], res.NetFlux)
			if measureErr == nil && photometry.WithinTolerance(lastX[i], lastY[i], res.X, res.Y, maxJump) && fluxOK {
				measurements[i] = trackedStarMeasurement{
					name:  name,
					lastX: lastX[i], lastY: lastY[i],
					res:                res,
					disp:               photometry.Displacement{DX: res.X - lastX[i], DY: res.Y - lastY[i]},
					withinOwnTolerance: true,
				}
				continue
			}
			if measureErr != nil {
				// A hard Measure failure (e.g. no signal in the search box at
				// all) is not something the ordinary group-pattern check
				// (below, which needs a displacement to compare) can
				// rescue directly — but it always gets a local
				// reacquireStar attempt first, even on the very first
				// failure after a success (gapFrames floored at 1): the
				// star may simply be sitting just outside the search box,
				// which reacquireStar can resolve immediately rather than
				// only after a gap has already accumulated. If THAT also
				// fails, this is reported as a patternMismatchErr (not a
				// hard, unretryable error): a large enough shared field
				// shift can push a star's search box onto a patch with no
				// signal at all, not just background noise, and that's
				// still exactly the case detectFieldShift exists to
				// recover from — the caller gets one retry with a
				// wide-area scan before giving up for real.
				reacq, reacqErr := reacquireStar(img, lastX[i], lastY[i], reacquireGapFrames(t.framesSinceSuccess, cadenceGap), lastFlux[i], cfg)
				if reacqErr != nil {
					return nil, false, fmt.Errorf("%s: %w", name, measureErr), nil
				}
				reacquiredAny = true
				measurements[i] = trackedStarMeasurement{
					name:  name,
					lastX: lastX[i], lastY: lastY[i],
					res:                reacq,
					disp:               photometry.Displacement{DX: reacq.X - lastX[i], DY: reacq.Y - lastY[i]},
					withinOwnTolerance: true,
				}
				continue
			}
			// Measure succeeded but exceeded this star's own tolerance. This
			// is NOT failed immediately (regardless of t.framesSinceSuccess):
			// the direct measurement's displacement is recorded as a
			// pending/unconfirmed candidate, and the group-pattern phase
			// below gets the chance to either confirm it belongs with the
			// group after all (a real, if unusually large, shared field
			// shift) or reacquire it near the consensus position instead.
			measurements[i] = trackedStarMeasurement{
				name:  name,
				lastX: lastX[i], lastY: lastY[i],
				res:                res,
				disp:               photometry.Displacement{DX: res.X - lastX[i], DY: res.Y - lastY[i]},
				withinOwnTolerance: false,
			}
		}

		// Group-pattern phase: every star not already confirmed within its own
		// tolerance (including ones that failed it outright above) is
		// evaluated against the group's consensus displacement. At least 2
		// stars are needed for a consensus to mean anything; with only 1 (no
		// comparison stars at all — not the normal case, since Process
		// requires at least one, but handled correctly regardless), a
		// tolerance failure falls back to reacquireStar directly, since
		// there's no group to check against.
		if len(measurements) < 2 {
			for i, m := range measurements {
				if m.withinOwnTolerance {
					continue
				}
				reacq, reacqErr := reacquireStar(img, m.lastX, m.lastY, reacquireGapFrames(t.framesSinceSuccess, cadenceGap), lastFlux[i], cfg)
				if reacqErr != nil {
					return nil, false, nil, fieldShiftError(m.name, m.lastX, m.lastY, m.res.X, m.res.Y, cfg.ToleranceLevel, maxJump)
				}
				reacquiredAny = true
				measurements[i] = trackedStarMeasurement{
					name:  m.name,
					lastX: m.lastX, lastY: m.lastY,
					res:                reacq,
					disp:               photometry.Displacement{DX: reacq.X - m.lastX, DY: reacq.Y - m.lastY},
					withinOwnTolerance: true,
				}
			}
			return measurements, reacquiredAny, nil, nil
		}

		disps := make([]photometry.Displacement, len(measurements))
		for i, m := range measurements {
			disps[i] = m.disp
		}
		consensus := photometry.MedianDisplacement(disps)
		patternMaxJump := patternToleranceMultiplier * maxJump
		// With exactly 2 tracked stars (target + 1 comparison — the
		// smallest group this branch ever runs for, since len<2 is
		// handled separately above), MedianDisplacement of 2 values is
		// just their average: the very star being checked always pulls
		// its own "consensus" halfway toward itself, so its deviation
		// from that consensus is mathematically always exactly HALF its
		// true error — never enough to exceed patternMaxJump on its own.
		// A real reported case: a comparison star slowly drifted onto an
		// empty patch of background over several frames (individually
		// unremarkable steps that never tripped its own tolerance, until
		// its flux — now checked above — finally revealed the drift);
		// with only 1 other tracked star, this consensus check could
		// never have caught it even if flux hadn't. reliableConsensus
		// gates the "failed own tolerance but agrees with consensus, so
		// accept it anyway" shortcut on there being at least 3 tracked
		// stars, where the median is a genuine majority vote that 1
		// outlier can't drag along with it.
		reliableConsensus := len(measurements) >= 3

		for i, m := range measurements {
			deviation := photometry.Distance(m.disp.DX, m.disp.DY, consensus.DX, consensus.DY)
			if m.withinOwnTolerance && deviation <= patternMaxJump {
				continue
			}
			if !m.withinOwnTolerance && reliableConsensus && deviation <= patternMaxJump {
				// Failed its own tolerance, but agrees with the group —
				// treat as a real, shared field shift rather than a
				// wrong lock, and accept the direct measurement as-is.
				continue
			}
			// Re-running photometry.Measure here would not help: it just
			// centroids on whatever signal is nearest the search box,
			// which is exactly the wrong star that got this star flagged
			// in the first place — reseeding the search center doesn't
			// change WHICH star is inside the box, only where the search
			// starts looking. reacquireStar is different: it runs
			// DetectStars over a local region and explicitly picks the
			// candidate closest to the expected position (here, the
			// consensus-predicted one), so it can reject a nearer-but-
			// wrong star in favor of a farther-but-correct one — which is
			// exactly the discrimination needed. Always eligible
			// (reacquireGapFrames floors at 1) regardless of
			// t.framesSinceSuccess, since a pattern mismatch is its own
			// independent justification for a reacquisition attempt; still
			// scaled up by cadenceGap when a missing file widened the real
			// elapsed time, same as the other two reacquireStar call sites.
			seedX := m.lastX + consensus.DX
			seedY := m.lastY + consensus.DY
			reacquired, reacqErr := reacquireStar(img, seedX, seedY, reacquireGapFrames(0, cadenceGap), lastFlux[i], cfg)
			if reacqErr != nil {
				if m.withinOwnTolerance {
					// The direct measurement already passed its OWN
					// tolerance check — it's a plausible position for this
					// star by itself, just one that happens to disagree
					// with this frame's group consensus by a bit more than
					// patternMaxJump allows. reacquireStar failing to find
					// something even better near the consensus-predicted
					// spot isn't evidence the direct measurement is wrong,
					// only that it couldn't be improved on. Falling back
					// to it (instead of failing the whole frame) avoids
					// discarding a good measurement over noise-level
					// pattern disagreement, and — critically — still
					// advances this star's tracked position, so a later
					// frame isn't left comparing against an increasingly
					// stale one. A star that failed its own tolerance
					// AND the pattern check has no such fallback: nothing
					// here vouches for its direct measurement, so a failed
					// reacquire still fails the frame via patternMismatchErr,
					// letting the caller retry with detectFieldShift.
					measurements[i] = m
					continue
				}
				return nil, false, patternMismatchError(m.name, deviation, patternMaxJump), nil
			}
			reacquiredAny = true
			measurements[i] = trackedStarMeasurement{
				name:  m.name,
				lastX: m.lastX, lastY: m.lastY,
				res:                reacquired,
				disp:               photometry.Displacement{DX: reacquired.X - m.lastX, DY: reacquired.Y - m.lastY},
				withinOwnTolerance: true,
			}
		}
		return measurements, reacquiredAny, nil, nil
	}

	measurements, reacquiredAny, patternMismatchErr, hardErr := attempt(lastX, lastY)
	if hardErr != nil {
		return photometry.Result{}, nil, 0, hardErr
	}
	if patternMismatchErr != nil {
		// The ordinary pass (seeded at last-known positions) couldn't
		// reconcile every star with the group consensus. Before giving up,
		// try ONE wide-area detectFieldShift scan — expensive (a
		// DetectStars pass over the whole image) but only paid on this
		// failure path, not every frame — to check whether a shared
		// field shift (e.g. the observer recentering the telescope)
		// rather than an ordinary wrong-star lock explains the mismatch.
		// If found, retry the whole attempt seeded from the shifted
		// positions; a real shared shift should then let every star pass
		// its own tolerance directly, without needing the pattern-check's
		// per-star reacquire fallback at all.
		if shiftDX, shiftDY, ok := detectFieldShift(img, names, lastX, lastY, cfg); ok {
			seedX := make([]float64, len(lastX))
			seedY := make([]float64, len(lastY))
			for i := range lastX {
				seedX[i] = lastX[i] + shiftDX
				seedY[i] = lastY[i] + shiftDY
			}
			retried, retriedReacquired, retriedMismatchErr, retriedHardErr := attempt(seedX, seedY)
			if retriedHardErr != nil {
				return photometry.Result{}, nil, 0, retriedHardErr
			}
			if retriedMismatchErr == nil {
				measurements, reacquiredAny = retried, retriedReacquired
			} else {
				return photometry.Result{}, nil, 0, patternMismatchErr
			}
		} else {
			return photometry.Result{}, nil, 0, patternMismatchErr
		}
	}

	// All stars resolved: commit tracked positions and build the result.
	targetRes = measurements[0].res
	targetDrift = photometry.Distance(measurements[0].lastX, measurements[0].lastY, targetRes.X, targetRes.Y)
	t.targetX, t.targetY = targetRes.X, targetRes.Y
	t.targetFlux = targetRes.NetFlux

	compResults = make([]photometry.Result, len(t.compNames))
	for i, m := range measurements[1:] {
		compResults[i] = m.res
		t.compX[i], t.compY[i] = m.res.X, m.res.Y
		t.compFlux[i] = m.res.NetFlux
	}

	if reacquiredAny {
		t.lastReacquireGap = t.framesSinceSuccess
	}
	t.framesSinceSuccess = 0
	return targetRes, compResults, targetDrift, nil
}

// patternMismatchError reports that a tracked star's frame-to-frame
// displacement disagreed with the rest of the group's consensus
// displacement by more than the pattern tolerance allows, even after a
// consensus-seeded reacquisition attempt — distinct from an ordinary
// fieldShiftError so the Series inspector can show the real cause: a
// likely lock onto the wrong (but real, nearby) star, not a genuine
// field shift affecting the whole frame.
func patternMismatchError(name string, deviation, maxDeviation float64) error {
	return fmt.Errorf("%s: displacement disagrees with the rest of the group (%.1fpx from consensus, max %.1fpx) — wrong-star lock suspected", name, deviation, maxDeviation)
}

// fieldShiftError reports that a tracked star moved farther between two
// consecutive frames than the current tolerance level allows.
func fieldShiftError(who string, prevX, prevY, newX, newY float64, level int, maxPixels float64) error {
	dist := math.Hypot(newX-prevX, newY-prevY)
	return fmt.Errorf("%s: field shift of %.1fpx exceeds tolerance (level %d, max %.1fpx)", who, dist, level, maxPixels)
}

const (
	// reacquireGrowthPxPerFrame is how many extra pixels of local search
	// radius (beyond the ordinary centroid box) are allowed per skipped
	// frame, and reacquireToleranceGrowthPxPerFrame is the matching
	// per-frame growth applied to the acceptance check on the reacquired
	// position — both capped at reacquireMaxGapFrames worth of growth so
	// an extremely long unattended gap doesn't grow the search area
	// without bound. Deliberately modest: the goal is to bridge ordinary
	// short exclusion gaps, not to paper over long stretches where the
	// star should really be re-marked by hand.
	reacquireGrowthPxPerFrame          = 2.0
	reacquireToleranceGrowthPxPerFrame = 1.5
	reacquireMaxGapFrames              = 15
	reacquireMinCounts                 = 1000.0 // absolute floor only, same as detectStarsAction; DetectStars combines it with an adaptive per-region threshold

	// fluxToleranceRatio is how many times brighter OR fainter than
	// expected a reacquired candidate's NetFlux is allowed to be. Wide on
	// purpose: NetFlux legitimately varies frame to frame with seeing,
	// transparency, and airmass (that's the signal Starflux measures), and
	// this check only needs to catch a categorically different star, not
	// ordinary photometric scatter. A real reported case had a wrong
	// candidate at ~1/7th (~0.15x) the expected flux; 3x in either
	// direction stays comfortably clear of normal variation while still
	// rejecting that kind of wrong-star mismatch.
	fluxToleranceRatio = 3.0
)

// fluxWithinTolerance reports whether candidateFlux is within
// fluxToleranceRatio of expectedFlux in either direction (brighter or
// fainter). Both non-positive fluxes are treated as within tolerance
// (nothing meaningful to compare); a non-positive candidateFlux against a
// positive expectedFlux is always out of tolerance.
func fluxWithinTolerance(expectedFlux, candidateFlux float64) bool {
	if expectedFlux <= 0 {
		return true
	}
	if candidateFlux <= 0 {
		return false
	}
	ratio := candidateFlux / expectedFlux
	return ratio >= 1/fluxToleranceRatio && ratio <= fluxToleranceRatio
}

// reacquireGapFrames combines framesSinceSuccess (skipped/errored attempts
// counted by index within the series) with cadenceGap (elapsed time between
// this and the last attempted image, in units of the series' typical
// frame interval — see jdCadenceGap) into the gapFrames value passed to
// reacquireStar, taking whichever signal indicates the larger real gap.
// framesSinceSuccess alone floored at 1 ensures the very first
// tolerance/measure failure after a success still gets a (minimally)
// grown search radius instead of none at all (it's 0 at that point since
// it's only incremented after the failure is recorded, but the failing
// star is already effectively one frame out of date). cadenceGap alone
// catches the complementary case framesSinceSuccess can't see at all: a
// file missing from disk between two present, back-to-back-in-the-series
// images, which advances no skip counter but still means real time (and
// real possible displacement) elapsed.
func reacquireGapFrames(framesSinceSuccess, cadenceGap int) int {
	gap := framesSinceSuccess
	if gap < 1 {
		gap = 1
	}
	if cadenceGap > gap {
		gap = cadenceGap
	}
	return gap
}

// reacquireStar attempts to relocate a star that drifted more than the
// ordinary per-frame tolerance allows, after gapFrames frames were skipped
// (excluded or errored) since it was last successfully tracked. It scans a
// LOCALLY BOUNDED region (photometry.DetectStars over a boundedPixelSource,
// radius growing with gapFrames up to reacquireMaxGapFrames) centered on
// the star's last-known-good position (lastX, lastY) — deliberately NOT
// the star's original manually-marked position, since the last-known-good
// position is the best available estimate after a short gap.
//
// Among DetectStars' candidates, it picks the one CLOSEST to
// (lastX, lastY) — not the brightest — since the goal is reacquiring one
// specific known star, not bulk field detection; picking by brightness
// risks locking onto an unrelated brighter neighbor. The closest candidate
// must still fall within a gap-scaled tolerance allowance; if no candidate
// exists in the region, or the closest one still exceeds the gap-scaled
// allowance, this returns an error and the caller falls back to its
// existing fieldShiftError path — reacquisition never silently accepts a
// candidate it can't justify by proximity to where the star was expected.
// This is what keeps a genuine field-shift/cloud/mount-slew event failing
// exactly as before: DetectStars won't find a plausible candidate near an
// uncorrupted last-known position if the star truly isn't there anymore.
//
// If expectedFlux is positive, the refined candidate's own NetFlux is also
// checked against it (within fluxToleranceRatio) before being accepted.
// Proximity alone isn't sufficient discrimination in a crowded field: a
// real reported case had reacquireStar geometrically accept a candidate
// within its gap-scaled position tolerance that was actually a different,
// ~7x fainter star sitting close to where the tracked (and much brighter)
// star was expected — proximity to the last-known position doesn't imply
// it's the same star, since a genuinely large gap (e.g. a file missing
// from the series) can put a wrong-but-nearby neighbor closer to that
// stale position than the real star's new one. expectedFlux == 0 (no
// prior successful measurement yet for this star) skips the check
// entirely, since there's nothing yet to compare against.
func reacquireStar(img *fits.Image, lastX, lastY float64, gapFrames int, expectedFlux float64, cfg config.Config) (photometry.Result, error) {
	growthFrames := gapFrames
	if growthFrames > reacquireMaxGapFrames {
		growthFrames = reacquireMaxGapFrames
	}
	searchHalfWidth := float64(cfg.CentroidHalfWidth) + float64(growthFrames)*reacquireGrowthPxPerFrame
	gapMaxJump := toleranceLevelToPixels(cfg.ToleranceLevel) + float64(growthFrames)*reacquireToleranceGrowthPxPerFrame

	region := boundedRegion(img, lastX, lastY, searchHalfWidth)
	candidates := photometry.DetectStars(region, reacquireMinCounts, 1, photometry.DefaultSigmaMultiplier)
	if len(candidates) == 0 {
		return photometry.Result{}, fmt.Errorf("reacquireStar: no candidate found within %.1fpx of (%.1f, %.1f)", searchHalfWidth, lastX, lastY)
	}

	best := closestDetection(candidates, lastX-float64(region.x0), lastY-float64(region.y0))
	bestX := best.X + float64(region.x0)
	bestY := best.Y + float64(region.y0)
	if photometry.Distance(lastX, lastY, bestX, bestY) > gapMaxJump {
		return photometry.Result{}, fmt.Errorf("reacquireStar: closest candidate at (%.1f, %.1f) exceeds gap-scaled tolerance %.1fpx", bestX, bestY, gapMaxJump)
	}

	// The final sub-pixel refinement below must not use a search box wide
	// enough to pull in a DIFFERENT candidate DetectStars already
	// resolved as a separate source — otherwise this step silently undoes
	// the discrimination DetectStars/closestDetection just did, biasing
	// the centroid back toward a nearby-but-wrong neighbor (this was a
	// real bug: a crowded pair of stars correctly told apart by
	// DetectStars, then re-blended by an unrestricted refinement pass).
	// Cap the refinement half-width at half the distance to the nearest
	// OTHER candidate, so its search box can never reach that neighbor.
	refineHalfWidth := float64(cfg.CentroidHalfWidth)
	if nearest, ok := nearestOtherCandidateDistance(candidates, best); ok {
		if maxSafe := nearest / 2; maxSafe < refineHalfWidth {
			refineHalfWidth = maxSafe
		}
	}
	if refineHalfWidth < 1 {
		refineHalfWidth = 1
	}

	res, err := photometry.Measure(img, int(bestX), int(bestY), int(refineHalfWidth), cfg.Aperture)
	if err != nil {
		return photometry.Result{}, fmt.Errorf("reacquireStar: %w", err)
	}
	if expectedFlux > 0 && !fluxWithinTolerance(expectedFlux, res.NetFlux) {
		return photometry.Result{}, fmt.Errorf("reacquireStar: candidate at (%.1f, %.1f) has flux %.0f, too far from expected %.0f — likely a different, wrong star", res.X, res.Y, res.NetFlux, expectedFlux)
	}
	return res, nil
}

// nearestOtherCandidateDistance returns the distance from best to the
// closest OTHER detection in candidates, and whether any other candidate
// exists at all (false if best is the only one).
func nearestOtherCandidateDistance(candidates []photometry.Detection, best photometry.Detection) (float64, bool) {
	found := false
	var nearest float64
	for _, c := range candidates {
		if c == best {
			continue
		}
		d := photometry.Distance(best.X, best.Y, c.X, c.Y)
		if !found || d < nearest {
			nearest = d
			found = true
		}
	}
	return nearest, found
}

// closestDetection returns the candidate nearest (x, y). candidates must
// be non-empty.
func closestDetection(candidates []photometry.Detection, x, y float64) photometry.Detection {
	best := candidates[0]
	bestDist := photometry.Distance(x, y, best.X, best.Y)
	for _, c := range candidates[1:] {
		if d := photometry.Distance(x, y, c.X, c.Y); d < bestDist {
			best, bestDist = c, d
		}
	}
	return best
}

// boundedPixelSource restricts a photometry.PixelSource to a rectangular
// sub-region, presenting local (0,0)-origin coordinates to a wrapped scan
// (photometry.DetectStars). Callers must translate returned Detection
// coordinates back to the source's coordinate space by adding x0/y0.
type boundedPixelSource struct {
	src            photometry.PixelSource
	x0, y0, x1, y1 int // inclusive bounds in src's coordinate space
}

func boundedRegion(src photometry.PixelSource, cx, cy, halfWidth float64) boundedPixelSource {
	x0 := clampInt(int(cx-halfWidth), 0, src.Width()-1)
	y0 := clampInt(int(cy-halfWidth), 0, src.Height()-1)
	x1 := clampInt(int(cx+halfWidth), 0, src.Width()-1)
	y1 := clampInt(int(cy+halfWidth), 0, src.Height()-1)
	return boundedPixelSource{src: src, x0: x0, y0: y0, x1: x1, y1: y1}
}

func (b boundedPixelSource) Width() int  { return b.x1 - b.x0 + 1 }
func (b boundedPixelSource) Height() int { return b.y1 - b.y0 + 1 }
func (b boundedPixelSource) At(x, y int) float64 {
	return b.src.At(b.x0+x, b.y0+y)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
