package fingerprint

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestParseFFmpegVersion(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"ffmpeg version n9.1-7-gb19b76de55-20261202 Copyright (c) 2000-2026\n", "9.1"},
		{"ffmpeg version 7.1.1 Copyright (c) 2000-2024\n", "7.1.1"},
		{"ffmpeg version 4.0-static\n", "4.0"},
		{"ffmpeg version 3.4.2\n", "3.4.2"},
		{"ffmpeg version unknown\n", ""},
		{"", ""},
	} {
		if got := parseFFmpegVersion(tc.in); got != tc.want {
			t.Errorf("parseFFmpegVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func writeFakeFFmpeg(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake ffmpeg")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProbeAndCheckFFmpeg(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		status := ProbeFFmpeg(context.Background())
		if status.Installed || status.Satisfied || status.ErrorCode != "tool_unavailable" {
			t.Fatalf("missing status = %+v", status)
		}
		if err := CheckFFmpeg(context.Background()); progress.ErrorCode(err) != "tool_unavailable" {
			t.Fatalf("missing err = %v", err)
		}
	})

	t.Run("unusable", func(t *testing.T) {
		t.Setenv("PATH", writeFakeFFmpeg(t, "exit 1"))
		status := ProbeFFmpeg(context.Background())
		if status.Installed || status.Satisfied || status.ErrorCode != "tool_unavailable" {
			t.Fatalf("unusable status = %+v", status)
		}
		if err := CheckFFmpeg(context.Background()); progress.ErrorCode(err) != "tool_unavailable" {
			t.Fatalf("unusable err = %v", err)
		}
	})

	t.Run("unrecognized", func(t *testing.T) {
		t.Setenv("PATH", writeFakeFFmpeg(t, "echo 'ffmpeg version git-snapshot'"))
		status := ProbeFFmpeg(context.Background())
		if !status.Installed || status.Satisfied || status.ErrorCode != "tool_outdated" {
			t.Fatalf("unrecognized status = %+v", status)
		}
		if err := CheckFFmpeg(context.Background()); progress.ErrorCode(err) != "tool_outdated" {
			t.Fatalf("unrecognized err = %v", err)
		}
	})

	t.Run("outdated", func(t *testing.T) {
		t.Setenv("PATH", writeFakeFFmpeg(t, "echo 'ffmpeg version 3.4.9'"))
		status := ProbeFFmpeg(context.Background())
		if !status.Installed || status.Satisfied || status.DetectedVersion != "3.4.9" || status.ErrorCode != "tool_outdated" {
			t.Fatalf("outdated status = %+v", status)
		}
		if err := CheckFFmpeg(context.Background()); progress.ErrorCode(err) != "tool_outdated" {
			t.Fatalf("outdated err = %v", err)
		}
	})

	t.Run("satisfied", func(t *testing.T) {
		t.Setenv("PATH", writeFakeFFmpeg(t, "echo 'ffmpeg version n7.1-1-gabcdef'"))
		status := ProbeFFmpeg(context.Background())
		if !status.Installed || !status.Satisfied || status.DetectedVersion != "7.1" || status.ErrorCode != "" {
			t.Fatalf("satisfied status = %+v", status)
		}
		if err := CheckFFmpeg(context.Background()); err != nil {
			t.Fatalf("satisfied err = %v", err)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		t.Setenv("PATH", writeFakeFFmpeg(t, "echo 'ffmpeg version 7.1.0'"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := CheckFFmpeg(ctx); err == nil {
			t.Fatal("expected cancelled error")
		}
	})
}
