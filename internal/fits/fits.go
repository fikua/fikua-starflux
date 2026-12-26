// Package fits reads FITS image files and exposes their pixel data and
// observation metadata for the photometry pipeline.
package fits

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"codeberg.org/astrogo/fitsio"
)

// Image holds a single FITS image's pixel data and the header fields the
// photometry and timeseries packages need.
type Image struct {
	W, H   int
	Pixels []float64 // row-major, length W*H

	Instrument string
	ExposureS  float64
	DateObs    string
	JD         float64 // Julian Date derived from DATE-OBS, 0 if unparsable

	MZero    float64 // photometric zero-point, only meaningful if HasMZero
	HasMZero bool    // whether the header carried an MZERO card
	Filter   string  // FILTER card value, "" if absent

	Path string // source file path, set by LoadDir

	// Included controls whether this image is measured by Process.
	// Session-only UI state (not derived from file contents), left as the
	// zero value (false) by Load/LoadDir/LoadFiles — callers that want the
	// "everything included by default" convention (Starflux's app layer)
	// set it explicitly after loading. Deliberately NOT persisted in saved
	// sessions.
	Included bool
}

// Width returns the image width in pixels.
func (img *Image) Width() int { return img.W }

// Height returns the image height in pixels.
func (img *Image) Height() int { return img.H }

// Load reads a FITS file from disk and returns its primary HDU as an Image.
func Load(path string) (*Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("fits: open %s: %w", path, err)
	}
	defer f.Close()

	file, err := fitsio.Open(f)
	if err != nil {
		return nil, fmt.Errorf("fits: parse %s: %w", path, err)
	}
	defer file.Close()

	if len(file.HDUs()) == 0 {
		return nil, fmt.Errorf("fits: %s: no image data (empty file?)", path)
	}
	hdu := file.HDU(0)
	header := hdu.Header()

	img, ok := hdu.(fitsio.Image)
	if !ok {
		return nil, fmt.Errorf("fits: %s: primary HDU is not an image", path)
	}

	axes := header.Axes()
	if len(axes) != 2 {
		return nil, fmt.Errorf("fits: %s: expected a 2D image, got axes %v", path, axes)
	}
	width, height := axes[0], axes[1]

	pixels, err := readPixels(img, header, width*height)
	if err != nil {
		return nil, fmt.Errorf("fits: %s: read pixels: %w", path, err)
	}

	dateObs := headerString(header, "DATE-OBS")
	mzero, hasMZero := headerFloatOK(header, "MZERO")

	return &Image{
		W:          width,
		H:          height,
		Pixels:     pixels,
		Instrument: headerString(header, "INSTRUME"),
		ExposureS:  headerFloat(header, "EXPTIME"),
		DateObs:    dateObs,
		JD:         julianDate(dateObs),
		MZero:      mzero,
		HasMZero:   hasMZero,
		Filter:     headerString(header, "FILTER"),
		Path:       path,
	}, nil
}

// LoadError records a single file's failure within a batch load, so callers
// can report which files failed and why without losing the images that
// loaded successfully.
type LoadError struct {
	Path string
	Err  error
}

func (e LoadError) Error() string {
	return fmt.Sprintf("%s: %v", e.Path, e.Err)
}

// LoadDir loads every FITS file (.fits, .fit, .fts, case-insensitive) found
// directly inside dir, sorted by filename, which for a normally-named
// observing session corresponds to acquisition order. Individual files that
// fail to load are reported in the returned errs rather than aborting the
// whole batch; err is non-nil only for a directory-level failure (unreadable
// directory, or no FITS files found at all).
func LoadDir(dir string) (images []*Image, errs []LoadError, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("fits: read dir %s: %w", dir, err)
	}

	var paths []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if IsFITSExt(e.Name()) {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}

	if len(paths) == 0 {
		return nil, nil, fmt.Errorf("fits: %s: no FITS files found", dir)
	}

	return LoadFiles(paths)
}

// LoadFiles loads each of the given FITS file paths, sorted by filename
// (which for a normally-named observing session corresponds to acquisition
// order). Files that fail to load are skipped and reported in errs; err is
// non-nil only if no files were given, or every file failed to load.
func LoadFiles(paths []string) (images []*Image, errs []LoadError, err error) {
	if len(paths) == 0 {
		return nil, nil, fmt.Errorf("fits: no files given")
	}

	sorted := append([]string(nil), paths...)
	sort.Slice(sorted, func(i, j int) bool {
		return filepath.Base(sorted[i]) < filepath.Base(sorted[j])
	})

	images = make([]*Image, 0, len(sorted))
	for _, path := range sorted {
		img, loadErr := Load(path)
		if loadErr != nil {
			errs = append(errs, LoadError{Path: path, Err: loadErr})
			continue
		}
		images = append(images, img)
	}

	if len(images) == 0 {
		return nil, errs, fmt.Errorf("fits: all %d file(s) failed to load", len(sorted))
	}
	return images, errs, nil
}

// IsFITSExt reports whether name has a recognized FITS file extension
// (.fits, .fit, .fts, case-insensitive).
func IsFITSExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".fits", ".fit", ".fts":
		return true
	default:
		return false
	}
}

// julianDate converts a FITS DATE-OBS string (ISO 8601, e.g.
// "2011-08-17T00:48:21" or "2011-08-17") to a Julian Date in UTC. A value
// without a time zone is taken as UTC. Returns 0 if it can't be parsed.
func julianDate(dateObs string) float64 {
	if dateObs == "" {
		return 0
	}
	layouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02",
	}
	var t time.Time
	var err error
	for _, layout := range layouts {
		t, err = time.Parse(layout, dateObs)
		if err == nil {
			break
		}
	}
	if err != nil {
		return 0
	}

	// Some observatories (e.g. MicroObservatory) write local time plus its
	// UTC offset; Julian Dates are always UTC.
	t = t.UTC()

	// Fliegel-Van Flandern algorithm for the Julian Day Number, plus the
	// fractional day from the time-of-day (JD 0 begins at noon UTC, hence
	// the 12h offset).
	y, m, d := t.Date()
	a := (14 - int(m)) / 12
	y2 := y + 4800 - a
	m2 := int(m) + 12*a - 3
	jdn := d + (153*m2+2)/5 + 365*y2 + y2/4 - y2/100 + y2/400 - 32045

	dayFrac := (float64(t.Hour())-12)/24 + float64(t.Minute())/1440 + float64(t.Second())/86400
	return float64(jdn) + dayFrac
}

// At returns the pixel intensity at (x, y), where x is the column and y is
// the row, both zero-based.
func (img *Image) At(x, y int) float64 {
	return img.Pixels[y*img.W+x]
}

// readPixels reads the raw pixel data using the type matching the image's
// bitpix (fitsio requires an exact match), converts it to float64, and
// applies BSCALE/BZERO rescaling per the FITS standard.
func readPixels(img fitsio.Image, header *fitsio.Header, n int) ([]float64, error) {
	bitpix := header.Bitpix()

	var out []float64
	switch bitpix {
	case 8:
		raw := make([]byte, n)
		if err := img.Read(&raw); err != nil {
			return nil, err
		}
		out = make([]float64, n)
		for i, v := range raw {
			out[i] = float64(v)
		}
	case 16:
		raw := make([]int16, n)
		if err := img.Read(&raw); err != nil {
			return nil, err
		}
		out = make([]float64, n)
		for i, v := range raw {
			out[i] = float64(v)
		}
	case 32:
		raw := make([]int32, n)
		if err := img.Read(&raw); err != nil {
			return nil, err
		}
		out = make([]float64, n)
		for i, v := range raw {
			out[i] = float64(v)
		}
	case 64:
		raw := make([]int64, n)
		if err := img.Read(&raw); err != nil {
			return nil, err
		}
		out = make([]float64, n)
		for i, v := range raw {
			out[i] = float64(v)
		}
	case -32:
		raw := make([]float32, n)
		if err := img.Read(&raw); err != nil {
			return nil, err
		}
		out = make([]float64, n)
		for i, v := range raw {
			out[i] = float64(v)
		}
	case -64:
		raw := make([]float64, n)
		if err := img.Read(&raw); err != nil {
			return nil, err
		}
		out = raw
	default:
		return nil, fmt.Errorf("unsupported bitpix %d", bitpix)
	}

	bzero := headerFloat(header, "BZERO")
	bscale := headerFloat(header, "BSCALE")
	if bscale == 0 {
		bscale = 1
	}
	if bzero != 0 || bscale != 1 {
		for i, v := range out {
			out[i] = v*bscale + bzero
		}
	}

	return out, nil
}

func headerString(h *fitsio.Header, key string) string {
	card := h.Get(key)
	if card == nil {
		return ""
	}
	if s, ok := card.Value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", card.Value)
}

func headerFloat(h *fitsio.Header, key string) float64 {
	v, _ := headerFloatOK(h, key)
	return v
}

// headerFloatOK is like headerFloat but also reports whether the card was
// present with a numeric value, so callers can distinguish "absent" from
// "present and legitimately zero".
func headerFloatOK(h *fitsio.Header, key string) (float64, bool) {
	card := h.Get(key)
	if card == nil {
		return 0, false
	}
	switch v := card.Value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}
