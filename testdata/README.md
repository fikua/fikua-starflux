# Test fixtures

Reference data from [FotoDif](../docs/fotodif/README.md), used to validate Starflux's photometry against a known-good implementation and to onboard new contributors.

Files under `fits/` are tracked with [Git LFS](https://git-lfs.com) — run `git lfs install` once, then clone/pull normally.

- `fits/` — 108 FITS frames (`v_000.fit`–`v_108.fit`, without `v_033.fit`) from a real differential photometry session, the same series FotoDif's own manual uses as its worked example.
- `external/hatp32/` — 142 FITS frames of a HAT-P-32 b transit (2017-12-20) from the [EXOTIC sample data](https://github.com/rzellem/EXOTIC_sampledata). They declare no licence, so they are not in the repository: `scripts/fetch-testdata.sh` downloads them.
- `limits.json` — the limits that `photobench check` enforces.
- `period-analysis/` — magnitude/Julian-date series (`i1.txt`–`i6.txt`) for validating period-analysis calculations.
- `tilt-correction/` — a light curve with atmospheric-extinction tilt, for validating tilt-correction calculations.

`period-analysis/i2.txt` is FotoDif 3.84's own output for the frames in `fits/`: the times match frame by frame. The measured star is at (506, 182) on `v_000.fit`, in zero-based pixels. FotoDif's aperture and comparison stars are not known.

## Photometry benchmark

```sh
scripts/fetch-testdata.sh          # once: HAT-P-32 b, about 90 MB
go run ./cmd/photobench check      # every metric against its limit
go test -tags acceptance ./acceptance/...
```

| Metric | What it says |
| --- | --- |
| `fotodif.matched` | frames measured, out of the 104 that FotoDif reports |
| `fotodif.mean_abs_diff` | mean difference with FotoDif, in magnitudes, without the constant offset (3 px aperture) |
| `synthetic.depth_error` | worst error on a synthetic transit of exactly 0.020 mag, over 5 noise draws |
| `constant.median_scatter` | noise of a typical constant star (4 px aperture, centroid 4, annulus 12–20) |
| `hatp32.depth_error` | difference with the published depth of HAT-P-32 b, with the default configuration and without the night's linear trend |

Losing more than 5 % of the images in any of the last three is an error, whatever the metric says.

Rules: the known truth wins over FotoDif. A limit is never relaxed to make a change pass, and no parameter is tuned for one series only. A better result is a reason to tighten the limit.

`photobench measure` measures any folder from the command line and writes a CSV light curve.
