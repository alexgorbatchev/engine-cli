package acquire

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestInspectHarnessesWithProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake agent-ask script")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 2.0.0; exit; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "agent-ask"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	client := Client{
		HarnessProbe: func(_ context.Context, id string) HarnessObservation {
			if id == "codex" {
				return HarnessObservation{Installed: true, Version: "0.98.0", SignedIn: true}
			}
			return HarnessObservation{Installed: true, Version: "1.2.3", SignedIn: false}
		},
	}
	report, err := client.InspectHarnesses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !report.AgentAskSatisfied || report.AgentAskVersion != "2.0.0" {
		t.Fatalf("unexpected agent-ask status: %+v", report)
	}
	if len(report.Harnesses) != 2 {
		t.Fatalf("expected 2 harnesses, got %+v", report.Harnesses)
	}
	codex, claude := report.Harnesses[0], report.Harnesses[1]
	if codex.ID != "codex" || !codex.Ready || codex.Status != "ready" || codex.ErrorCode != "" || len(codex.Models) == 0 {
		t.Fatalf("unexpected codex status: %+v", codex)
	}
	if claude.ID != "claude" || claude.Ready || claude.Status != "not_signed_in" || claude.ErrorCode != "harness_not_signed_in" || len(claude.Models) == 0 {
		t.Fatalf("unexpected claude status: %+v", claude)
	}
}

func TestInspectHarnessesMissingAgentAskAndNotInstalled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	client := Client{
		HarnessProbe: func(_ context.Context, _ string) HarnessObservation {
			return HarnessObservation{}
		},
	}
	report, err := client.InspectHarnesses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.AgentAskSatisfied || report.AgentAskErrorCode == "" || report.AgentAskError == "" {
		t.Fatalf("expected missing agent-ask error: %+v", report)
	}
	for _, h := range report.Harnesses {
		if h.Installed || h.Ready || h.Status != "not_installed" || h.ErrorCode != "harness_not_installed" {
			t.Fatalf("expected not_installed for %s: %+v", h.ID, h)
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.InspectHarnesses(cancelled); err == nil {
		t.Fatal("expected cancelled error")
	}
}

func TestProbeHostHarnessAndSignedIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake binary")
	}
	binDir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("PATH", binDir)

	if obs := probeHostHarness(context.Background(), "codex"); obs.Installed {
		t.Fatalf("unexpected installed codex: %+v", obs)
	}
	if probeHarnessSignedIn("unknown") {
		t.Fatal("unknown harness should not be signed in")
	}
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte("#!/bin/sh\necho 'codex 0.99.1'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	obs := probeHostHarness(context.Background(), "codex")
	if !obs.Installed || obs.Version != "codex 0.99.1" || obs.SignedIn {
		t.Fatalf("expected installed unsigned codex: %+v", obs)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"token":"x"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !probeHarnessSignedIn("codex") {
		t.Fatal("expected codex auth.json to mark signed in")
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(`{"ok":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	claudeObs := probeHostHarness(context.Background(), "claude")
	if !claudeObs.Installed || claudeObs.Version != "" || !claudeObs.SignedIn {
		t.Fatalf("expected installed signed-in claude with empty version on exit 1: %+v", claudeObs)
	}
	t.Setenv("OPENAI_API_KEY", "test")
	t.Setenv("ANTHROPIC_API_KEY", "test")
	if !probeHarnessSignedIn("codex") || !probeHarnessSignedIn("claude") {
		t.Fatal("expected env keys to mark signed in")
	}
}
