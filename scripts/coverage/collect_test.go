package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestCollectRunsRealTestsAndPublishesOnlySuccess(t *testing.T) {
	// The tiny module exercises the complete-suite producer of Linux and macOS.
	// Windows selections belong to the application's package graph and run in
	// the native CI job.
	if runtime.GOOS == "windows" {
		t.Skip("complete-suite producer runs on Linux and macOS")
	}
	fixtureModule(t)
	var out bytes.Buffer
	dir, err := collect(t.Context(), "", &out)
	if err != nil {
		t.Fatalf("collect: %v\n%s", err, out.String())
	}
	m := loadCollection(t, dir)
	if len(m.Profiles) != 1 {
		t.Fatalf("profiles: %v", m.Profiles)
	}
	wantError(t, check(t.Context(), []string{dir}, true, &out), "")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("test scratch retained: %s", entry.Name())
		}
	}
	wantError(t, run(t.Context(), []string{"collect", "--output", dir}, &out, &out), "creating new coverage output")
	out.Reset()
	wantError(t, run(t.Context(), []string{"collect", "--host-check", "--output", ".tmp/second"}, &out, &out), "")
	if !strings.Contains(out.String(), "coverage collection:") {
		t.Fatal(out.String())
	}
	write(t, "value_test.go", "package fixture\nimport \"testing\"\nfunc TestValue(t *testing.T) { t.Fatal(\"failure must invalidate the producer\") }\n")
	_, err = collect(t.Context(), ".tmp/failed", &out)
	wantError(t, err, "no completion manifest written")
	if _, err := os.Stat(filepath.Join(".tmp/failed", manifestName)); !os.IsNotExist(err) {
		t.Fatalf("failed producer published manifest: %v", err)
	}
	write(t, "value_test.go", "package fixture\nimport (\"testing\";\"os\")\nfunc TestValue(t *testing.T) { if err:=os.WriteFile(\"changed.txt\",[]byte(\"changed\"),0600);err!=nil{t.Fatal(err)} }\n")
	_, err = collect(t.Context(), ".tmp/changed", &out)
	wantError(t, err, "source changed during coverage")
	if _, err := os.Stat(filepath.Join(".tmp/changed", manifestName)); !os.IsNotExist(err) {
		t.Fatalf("changed source published manifest: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = collect(ctx, ".tmp/cancelled", &out)
	if err == nil {
		t.Fatal("cancelled collection succeeded")
	}
}

func TestCollectorUsesSystemTempAndLimitsEachPackage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("complete-suite producer runs on Linux and macOS")
	}
	fixtureModule(t)
	tempParent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tempAlias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(tempParent, tempAlias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tempAlias)
	t.Setenv("ENGINE_COVERAGE_EXPECTED_TEMP_PARENT", tempParent)
	// go test aborts a package that is still running at its deadline.
	write(t, "value_test.go", `package fixture
import ("os"; "path/filepath"; "testing"; "time")
func TestValue(t *testing.T) {
 deadline,ok:=t.Deadline()
 if left:=time.Until(deadline); !ok || left<39*time.Minute || left>40*time.Minute { t.Fatalf("package deadline in %v (set: %v)", left, ok) }
 if got, want := filepath.Dir(os.TempDir()), os.Getenv("ENGINE_COVERAGE_EXPECTED_TEMP_PARENT"); got != want {
  t.Fatalf("test scratch parent = %q, want %q", got, want)
 }
 if Value()!=42 { t.Fatal("wrong value") }
}
`)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"collect"}, &out, &out); err != nil {
		t.Fatalf("collect: %v\n%s", err, out.String())
	}
	entries, err := os.ReadDir(tempParent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("test scratch retained: %v", entries)
	}
}

func TestLinuxAndMacOSRunTheCompleteSuite(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		if got := testBatches(goos); !reflect.DeepEqual(got, [][]string{{"./..."}}) {
			t.Fatalf("%s batches = %v, want the complete suite", goos, got)
		}
	}
	windows := testBatches("windows")
	if len(windows) < 2 || !reflect.DeepEqual(windows[0], []string{"-run", "^$", "./..."}) {
		t.Fatalf("windows batches = %v, want every package compiled before its native qualification suites", windows)
	}
}

func TestCollectionWithholdsManifestWhenScratchCleanupFails(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("requires unprivileged Linux filesystem permissions")
	}
	fixtureModule(t)
	tempParent := t.TempDir()
	t.Setenv("TMPDIR", tempParent)
	write(t, "value_test.go", `package fixture
import ("testing";"os";"path/filepath")
func TestLockedScratch(t *testing.T) {
 dir:=filepath.Join(os.Getenv("GOTMPDIR"),"locked")
 if err:=os.Mkdir(dir,0700);err!=nil{t.Fatal(err)}
 if err:=os.WriteFile(filepath.Join(dir,"result"),[]byte("owned scratch"),0600);err!=nil{t.Fatal(err)}
 if err:=os.Chmod(dir,0500);err!=nil{t.Fatal(err)}
}
`)
	t.Cleanup(func() {
		matches, err := filepath.Glob(filepath.Join(tempParent, "engine-cli-coverage-*", "locked"))
		if err != nil {
			t.Error(err)
		}
		for _, name := range matches {
			if err := os.Chmod(name, 0700); err != nil {
				t.Error(err)
			}
		}
	})
	var output bytes.Buffer
	_, err := collect(t.Context(), ".tmp/rejected", &output)
	wantError(t, err, "removing test scratch")
	if _, err := os.Stat(filepath.Join(".tmp/rejected", manifestName)); !os.IsNotExist(err) {
		t.Fatalf("failed cleanup published a completion manifest: %v", err)
	}
}

func TestCollectRejectsUnusableScratch(t *testing.T) {
	fixtureModule(t)
	var out bytes.Buffer
	write(t, ".tmp", "existing file")
	if _, err := collect(t.Context(), "", &out); err == nil {
		t.Fatal("collector accepted a file as its output parent")
	}
	if data, err := os.ReadFile(".tmp"); err != nil || string(data) != "existing file" {
		t.Fatalf("collector overwrote existing path: %q, %v", data, err)
	}
	if err := os.Remove(".tmp"); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, missing)
	}
	if _, err := collect(t.Context(), ".tmp/rejected", &out); err == nil {
		t.Fatal("collector ignored an unavailable explicit scratch directory")
	}
	if entries, err := os.ReadDir(".tmp/rejected"); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected output after scratch failure: %v, %v", entries, err)
	}
}

func TestCollectWithholdsReportWhenInventoryFails(t *testing.T) {
	fixtureModule(t)
	write(t, "go.mod", "module example.test/fixture\ninvalid-directive\n")
	var out bytes.Buffer
	_, err := collect(t.Context(), ".tmp/invalid", &out)
	wantError(t, err, "invalid-directive")
	if _, err := os.Stat(filepath.Join(".tmp/invalid", manifestName)); !os.IsNotExist(err) {
		t.Fatalf("invalid module published a manifest: %v", err)
	}
}
