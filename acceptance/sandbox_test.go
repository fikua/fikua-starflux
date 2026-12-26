package acceptance

import (
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sandbox runs the real scripts of a job, in order and in an empty folder.
// The programs that would reach the outside are replaced with fake ones.
type sandbox struct {
	job      job
	event    event
	dir      string // where the job works
	tools    string // the fake programs and what they write down
	env      []string
	onAction func(step) // what a `uses:` step does
	failed   bool
	output   strings.Builder
}

func newSandbox(t *testing.T, j job, e event, programs map[string]string) *sandbox {
	t.Helper()
	box := &sandbox{job: j, event: e, dir: t.TempDir(), tools: t.TempDir(), onAction: func(step) {}}
	for name, text := range programs {
		write(t, filepath.Join(box.tools, name), text, 0o700)
	}
	write(t, filepath.Join(box.tools, "tmp", ".keep"), "", 0o600)
	return box
}

// runJob runs the steps like GitHub: after a failure, only the ones whose
// condition asks for it.
func (b *sandbox) runJob(t *testing.T) {
	t.Helper()
	for _, s := range b.job.steps {
		if !s.runsOn(t, b.job, b.event, b.failed) {
			continue
		}
		if action(s) == "actions/checkout" {
			linkRepository(t, b.dir)
		}
		if s.run == "" {
			b.onAction(s)
			continue
		}
		text, err := b.runScript(s)
		b.output.WriteString(text)
		b.failed = b.failed || (err != nil && !s.hidesFailure)
	}
}

func (b *sandbox) runScript(s step) (string, error) {
	values := b.event.values()
	maps.Copy(values, b.job.values)
	env := append([]string{
		"PATH=" + b.tools + ":/usr/bin:/bin:/usr/sbin:/sbin", "FAKE=" + b.tools, "HOME=" + b.dir, "RUNNER_TEMP=" + b.tools + "/tmp",
		"GITHUB_WORKSPACE=" + b.dir, "GITHUB_EVENT_NAME=" + b.event.name, "GITHUB_REF=" + b.event.ref,
		"GITHUB_REF_NAME=" + b.event.refName(), "GITHUB_REF_TYPE=" + values["github.ref_type"],
		"GITHUB_REPOSITORY=" + values["github.repository"], "GITHUB_OUTPUT=" + b.tools + "/output",
		"GITHUB_ENV=" + b.tools + "/env", "GITHUB_STEP_SUMMARY=" + b.tools + "/summary",
	}, b.env...)
	for _, source := range []map[string]string{b.job.env, s.env} {
		for key, value := range source {
			env = append(env, key+"="+fill(value, values, ""))
		}
	}
	// The scripts must not write in the /tmp of who runs the tests.
	text := strings.ReplaceAll(fill(s.run, values, ""), "/tmp", b.tools+"/tmp")

	// In a container GitHub uses sh, not bash, when the step does not say.
	var cmd *exec.Cmd
	switch {
	case s.shell == "bash":
		cmd = exec.Command("/bin/bash", "-e", "-o", "pipefail", "-c", text)
	case s.shell == "sh", s.shell == "" && b.job.container != "":
		cmd = exec.Command("/bin/sh", "-e", "-c", text)
	default:
		cmd = exec.Command("/bin/bash", "-e", "-c", text)
	}
	cmd.Dir, cmd.Env = b.dir, env
	output, err := cmd.CombinedOutput()
	return string(output), err
}
