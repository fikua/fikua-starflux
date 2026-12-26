//go:build acceptance

package acceptance

import (
	"math"
	"os"
	"sort"
	"testing"

	"codeberg.org/astrogo/fitsio"
)

// brightestStars returns the n brightest stars of a 16-bit FITS image, by
// flux inside 4 px, ignoring those closer than margin to an edge. It is
// independent of the star finder of the app on purpose.
func brightestStars(t *testing.T, path string, n, margin int) []xy {
	t.Helper()
	w, h, pix := readFITS16(t, path)
	at := func(x, y int) float64 { return pix[y*w+x] }
	sky := median(pix)

	type candidate struct {
		pos  xy
		flux float64
	}
	var found []candidate
	for y := margin; y < h-margin; y++ {
		for x := margin; x < w-margin; x++ {
			if at(x, y) < sky*1.05 || !isPeak(at, x, y) {
				continue
			}
			var flux float64
			for dy := -4; dy <= 4; dy++ {
				for dx := -4; dx <= 4; dx++ {
					if dx*dx+dy*dy <= 16 {
						flux += at(x+dx, y+dy) - sky
					}
				}
			}
			found = append(found, candidate{xy{float64(x), float64(y)}, flux})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].flux > found[j].flux })

	var stars []xy
next:
	for _, c := range found {
		for _, s := range stars {
			if math.Hypot(c.pos.x-s.x, c.pos.y-s.y) < 8 {
				continue next // the same star
			}
		}
		if stars = append(stars, c.pos); len(stars) == n {
			return stars
		}
	}
	t.Fatalf("only %d stars found in %s, need %d", len(stars), path, n)
	return nil
}

// isPeak reports whether the pixel is the highest of its 5x5 neighbourhood.
func isPeak(at func(x, y int) float64, x, y int) bool {
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			if at(x+dx, y+dy) > at(x, y) {
				return false
			}
		}
	}
	return true
}

func readFITS16(t *testing.T, path string) (w, h int, pix []float64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	file, err := fitsio.Open(f)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	defer file.Close()
	img, ok := file.HDU(0).(fitsio.Image)
	if !ok || img.Header().Bitpix() != 16 || len(img.Header().Axes()) != 2 {
		t.Fatalf("%s is not a 16-bit image", path)
	}
	w, h = img.Header().Axes()[0], img.Header().Axes()[1]
	raw := make([]int16, w*h)
	if err := img.Read(&raw); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	pix = make([]float64, len(raw))
	for i, v := range raw {
		pix[i] = float64(v) + 32768 // BZERO of these files
	}
	return w, h, pix
}
