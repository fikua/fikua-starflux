package acceptance

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What readelf, objdump and file say about a program of each processor.
var processors = map[string]struct{ readelf, objdump, file string }{
	"amd64": {"Advanced Micro Devices X86-64", "i386:x86-64", "x86-64"},
	"arm64": {"AArch64", "aarch64", "ARM aarch64"},
}

// The fake programs of the Linux job. `fyne package` leaves a package like the
// real one (starflux/usr/local/bin/starflux); readelf, objdump and file say of
// that program what the test wants, and fail for any other file.
var linuxPrograms = map[string]string{
	"apt-get": "#!/bin/sh\n",
	"apt":     "#!/bin/sh\n",
	"git":     "#!/bin/sh\n",
	"sudo":    "#!/bin/sh\nexec \"$@\"\n",
	"go":      "#!/bin/sh\necho \"$FAKE/fyne\"\n",
	"fyne": `#!/bin/sh
mkdir -p "$FAKE/package/starflux/usr/local/bin"
echo "fake program" > "$FAKE/package/starflux/usr/local/bin/starflux"
tar -cJf starflux.tar.xz -C "$FAKE/package" starflux
`,
	"readelf": knowsTheProgram + `
case "$1" in
-h | --file-header | -a) echo "  Class:                             ELF64"; echo "  Machine:                           $READELF" ;;
esac
case "$1" in
-V | --version-info | -W | -s | --dyn-syms | -a) echo "$SYMBOLS" ;;
esac
`,
	"objdump": knowsTheProgram + `
case "$1" in
-f | -x) echo "architecture: $OBJDUMP, flags 0x00000150:" ;;
esac
case "$1" in
-T | -p | -x) echo "$SYMBOLS" ;;
esac
`,
	"file": knowsTheProgram + `
echo "starflux: ELF 64-bit LSB pie executable, $FILE, dynamically linked"
`,
}

const knowsTheProgram = `#!/bin/sh
for last in "$@"; do :; done
grep -q "fake program" "$last" || exit 1
`

// Example 5: the Linux application opens on Ubuntu 22.04 (glibc 2.35), on
// Intel and on ARM. A package that would not open stops the job that builds
// it, before its file goes anywhere.
func TestExample5_ALinuxPackageThatWouldNotOpenIsNotUploaded(t *testing.T) {
	w, p := publisher(t)
	checked := map[string]bool{}
	for _, j := range builders(t, w, p) {
		if !strings.Contains(j.runsOnLabel, "ubuntu") && !strings.Contains(j.runsOnLabel, "linux") {
			continue
		}
		own, other := "amd64", "arm64"
		if strings.Contains(j.runsOnLabel, "arm") {
			own, other = other, own
		}
		checked[own] = true
		// 2.9 is older than 2.34, although it is not in alphabetical order.
		for _, test := range []struct {
			name, processor string
			glibc           []string
			uploaded        bool
		}{
			{"needs glibc 2.34", own, []string{"2.17", "2.34", "2.9"}, true},
			{"needs glibc 2.35, the one of Ubuntu 22.04", own, []string{"2.35", "2.4"}, true},
			{"needs glibc 2.36", own, []string{"2.36", "2.34", "2.9"}, false},
			{"needs glibc 2.39", own, []string{"2.9", "2.39"}, false},
			{"is for " + other, other, []string{"2.34"}, false},
		} {
			t.Run(own+"/"+test.name, func(t *testing.T) {
				for _, e := range []event{versionTag, pullRequest} {
					checkLinuxPackage(t, j, e, own, test.processor, test.glibc, test.uploaded)
				}
			})
		}
	}
	for processor := range processors {
		if !checked[processor] {
			t.Errorf("no job builds the Linux package on %s", processor)
		}
	}
}

func checkLinuxPackage(t *testing.T, j job, e event, own, processor string, glibc []string, want bool) {
	t.Helper()
	box := newSandbox(t, j, e, linuxPrograms)
	var symbols []string
	for _, version := range glibc {
		symbols = append(symbols, "0000000000000000      DF *UND*	0000000000000000 (GLIBC_"+version+") symbol")
	}
	says := processors[processor]
	box.env = []string{
		"READELF=" + says.readelf, "OBJDUMP=" + says.objdump, "FILE=" + says.file, "SYMBOLS=" + strings.Join(symbols, "\n"),
	}
	var uploaded []string
	box.onAction = func(s step) {
		if action(s) != "actions/upload-artifact" {
			return
		}
		found, err := filepath.Glob(filepath.Join(box.dir, s.with["path"]))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range found {
			uploaded = append(uploaded, path.Base(filepath.ToSlash(name)))
		}
	}
	box.runJob(t)
	name := "starflux-linux-" + own + ".tar.gz"
	if want && (box.failed || !slices.Equal(uploaded, []string{name})) {
		t.Errorf("%s: a good package does not arrive: uploaded %v, want %s\n%s", e, uploaded, name, box.output.String())
	}
	if !want && (!box.failed || len(uploaded) > 0) {
		t.Errorf("%s: the job does not stop: failed = %v, uploaded %v\n%s", e, box.failed, uploaded, box.output.String())
	}
}
