package acquire

import (
	"context"
	"testing"
)

func TestUpstreamFailureCodes(t *testing.T) {
	c := Client{Runner: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"status":"error","error":"private tool detail","tracks":[{"error":"private track detail"}],"results":[{"error":"private tags detail"}],"dependencies":[{"error":"private dependency detail"}]}`), nil
	}}
	for _, result := range []any{&TrackResult{}, &MixResult{}, &TagResult{}, &Dependencies{}, &Upgrade{}} {
		if err := c.run(context.Background(), "test", nil, result); err != nil {
			t.Fatal(err)
		}
		switch v := result.(type) {
		case *TrackResult:
			if v.ErrorCode != "tool_failed" {
				t.Fatal(v)
			}
		case *MixResult:
			if v.ErrorCode != "tool_failed" || v.Tracks[0].ErrorCode != "tool_failed" {
				t.Fatal(v)
			}
		case *TagResult:
			if v.ErrorCode != "tool_failed" || v.Results[0].ErrorCode != "tool_failed" {
				t.Fatal(v)
			}
		case *Dependencies:
			if v.ErrorCode != "tool_failed" || v.Dependencies[0].ErrorCode != "tool_failed" {
				t.Fatal(v)
			}
		case *Upgrade:
			if v.ErrorCode != "tool_failed" {
				t.Fatal(v)
			}
		}
	}
}

func TestTrackFingerprintRejectedCode(t *testing.T) {
	c := Client{Runner: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"status":"error","error":"all candidates failed acoustic fingerprint mismatch","tracks":[{"error":"fingerprint rejected by confirmation"}]}`), nil
	}}
	tr := &TrackResult{}
	if err := c.run(context.Background(), "test", nil, tr); err != nil {
		t.Fatal(err)
	}
	if tr.ErrorCode != "fetch_fingerprint_rejected" {
		t.Fatalf("TrackResult.ErrorCode = %q, want fetch_fingerprint_rejected", tr.ErrorCode)
	}
	mr := &MixResult{}
	if err := c.run(context.Background(), "test", nil, mr); err != nil {
		t.Fatal(err)
	}
	if mr.Tracks[0].ErrorCode != "fetch_fingerprint_rejected" {
		t.Fatalf("MixResult.Tracks[0].ErrorCode = %q, want fetch_fingerprint_rejected", mr.Tracks[0].ErrorCode)
	}
}

func TestVerifyFailureClassification(t *testing.T) {
	cases := []struct {
		message string
		want    string
	}{
		{"Failed to resolve example.invalid", "source_unreachable"},
		{"audio file not found: stat /nope/missing.mp3: no such file or directory", "file_not_found"},
		{"read /music/folder: is a directory", "path_is_directory"},
		{"open /music/locked.mp3: permission denied", "permission_denied"},
		{"Invalid data found when processing input", "unsupported_audio_format"},
		{"unrelated error", ""},
	}
	for _, tc := range cases {
		if got := ClassifyVerifyFailure(tc.message); got != tc.want {
			t.Fatalf("ClassifyVerifyFailure(%q) = %q, want %q", tc.message, got, tc.want)
		}
	}
	c := Client{Runner: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"status":"error","error":"Failed to resolve example.invalid"}`), nil
	}}
	if _, err := c.Verify(context.Background(), "https://example.invalid/track.mp3", VerifyOptions{}); err == nil {
		t.Fatal("expected verify error")
	} else if got := err.Error(); got == "" {
		t.Fatal("expected error text")
	}
}
