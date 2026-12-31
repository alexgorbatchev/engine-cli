package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// captureStdout returns what run wrote to the process's standard output.
func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	original := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = original }()
	run()
	written, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(written)
}

// executeSplit runs a command and returns what it wrote to standard output and to standard error.
func executeSplit(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	command := newRootCommand()
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs(args)
	err := command.ExecuteContext(t.Context())
	return stdout.String(), stderr.String(), err
}

func TestResultsGoToStandardOutput(t *testing.T) {
	lib, source := analysisCLILibrary(t)
	for _, mode := range []string{"0", "1"} {
		t.Setenv("AGENT", mode)
		for _, step := range []struct {
			result string
			args   []string
		}{
			{"beat", []string{"--no-backup", "track", "add", source}},
			{"Set " + mode, []string{"--no-backup", "playlist", "create", "Set " + mode}},
			{"Set " + mode, []string{"playlist", "list"}},
			{"Set " + mode, []string{"playlist", "tree"}},
		} {
			args := step.args
			// cobra's own Print helpers fall back to standard error, so leave the output writer unset for them.
			var stderr bytes.Buffer
			command := newRootCommand()
			command.SetErr(&stderr)
			command.SetArgs(append([]string{"--lib-dir", lib}, args...))
			stdout := captureStdout(t, func() {
				if err := command.ExecuteContext(t.Context()); err != nil {
					t.Fatalf("%v: %v", args, err)
				}
			})
			// Progress belongs on standard error; the result does not.
			if !strings.Contains(stdout, step.result) || strings.Contains(stderr.String(), step.result) {
				t.Fatalf("AGENT=%s %v: stdout=%q stderr=%q", mode, args, stdout, stderr.String())
			}
		}
	}
}

func TestFailedOperationWithoutJSONReportsItsError(t *testing.T) {
	lib := intakeCLILibrary(t)
	stdout, _, err := executeSplit(t, "--lib-dir", lib, "intake", "import-review", "99")
	if err == nil || stdout != "" {
		t.Fatalf("stdout=%q err=%v", stdout, err)
	}
}

func TestArtworkImportAcceptsOneTrack(t *testing.T) {
	lib, source := analysisCLILibrary(t)
	if _, err := executeCommand("--lib-dir", lib, "--no-backup", "track", "add", source); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := executeSplit(t, "--lib-dir", lib, "track", "artwork", "import", "1", "--dry-run", "--json")
	if err != nil || !strings.Contains(stdout, "plan_token") {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
}
