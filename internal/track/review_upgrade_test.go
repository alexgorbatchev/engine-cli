package track

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestTrackPreparedUpgradeDetectsChangesAfterPreview(t *testing.T) {
	ctx := t.Context()
	for _, scenario := range []string{"timing changed", "audio changed", "track removed", "conflicting timing choices"} {
		t.Run(scenario, func(t *testing.T) {
			d, lib, _ := createTestDB(t)
			original := filepath.Join(lib, "original.mp3")
			staged := filepath.Join(t.TempDir(), "candidate.m4a")
			for path, contents := range map[string]string{original: "original", staged: "replacement"} {
				if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.Exec("INSERT INTO Track(id,path,title) VALUES(1,'original.mp3','Curated')"); err != nil {
				t.Fatal(err)
			}
			verifications := 0
			opts := UpgradeOptions{
				KnownMedia:  func(context.Context) (map[string][]string, []string, error) { return nil, nil, nil },
				StagedAudio: func(context.Context) (*os.File, error) { return os.Open(staged) },
				Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
					path := args[len(args)-1]
					switch tool {
					case "fetch-track":
						if args[0] != "verify" {
							t.Fatalf("attempted to acquire remote audio: %v", args)
						}
						verifications++
						bandwidth := 16000
						if filepath.Base(path) != "original.mp3" {
							bandwidth = 20000
							if data, err := os.ReadFile(path); err != nil || string(data) != "replacement" || path == staged {
								t.Fatalf("verification did not receive the private copy: %q %v", data, err)
							}
						}
						return json.Marshal(map[string]any{"status": "success", "verification": fakeVerdict(t, args, bandwidth, false)})
					case "ffprobe":
						return []byte(`{"format":{"duration":"300","bit_rate":"256000"},"streams":[{"codec_type":"audio","codec_name":"aac"}]}`), nil
					case "ffmpeg":
						return nil, os.WriteFile(path, []byte("prepared"), 0600)
					default:
						t.Fatalf("unexpected tool %s", tool)
						return nil, nil
					}
				},
			}
			prepared, err := PrepareUpgrade(ctx, d, lib, "1", opts)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if prepared != nil {
					prepared.Close()
				}
			}()
			file, err := prepared.OpenAudio()
			if err != nil {
				t.Fatal(err)
			}
			private := file.Name()
			contents, readErr := io.ReadAll(file)
			if err := errors.Join(readErr, file.Close()); err != nil || string(contents) != "prepared" ||
				prepared.TargetName != "original.m4a" || verifications != 2 {
				t.Fatalf("wrong prepared upgrade: %q %q verification calls=%d %v", contents, prepared.TargetName, verifications, err)
			}
			originalContents := "original"
			switch scenario {
			case "timing changed":
				if _, err := d.Exec("CREATE TABLE PerformanceData(trackId INTEGER,beatData BLOB,quickCues BLOB,loops BLOB,activeOnLoadLoops INTEGER); INSERT INTO PerformanceData(trackId,activeOnLoadLoops) VALUES(1,1)"); err != nil {
					t.Fatal(err)
				}
			case "audio changed":
				originalContents = "original changed after review"
				if err := os.WriteFile(original, []byte(originalContents), 0600); err != nil {
					t.Fatal(err)
				}
			case "track removed":
				if _, err := d.Exec("DELETE FROM Track WHERE id=1"); err != nil {
					t.Fatal(err)
				}
			}
			conflict := scenario == "conflicting timing choices"
			if _, err := prepared.Apply(ctx, d, conflict, conflict); err == nil {
				t.Fatal("applied a stale or invalid review")
			} else if conflict {
				if err.Error() != "choose keep_timing or clear_timing, not both" {
					t.Fatalf("unexpected timing validation error: %v", err)
				}
			} else if progress.ErrorCode(err) != "upgrade_plan_stale" {
				t.Fatalf("unexpected rejection: %v", err)
			}
			if got, err := os.ReadFile(original); err != nil || string(got) != originalContents {
				t.Fatalf("apply changed the original: %q %v", got, err)
			}
			if _, err := os.Stat(filepath.Join(lib, prepared.TargetName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused apply published a replacement: %v", err)
			}
			prepared.Close()
			prepared = nil
			if _, err := os.Stat(private); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private replacement survived close: %v", err)
			}
		})
	}
}

func TestTrackPreparedUpgradeRefusesUnverifiedStagedAudio(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
		err      error
		message  string
	}{
		{"tool failure", "", errors.New("verifier unavailable"), "verifier unavailable"},
		{"malformed result", "not JSON", nil, "invalid character"},
		{"missing verdict", `{"status":"success"}`, nil, "did not verify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, lib, _ := createTestDB(t)
			original := filepath.Join(lib, "original.mp3")
			if err := os.WriteFile(original, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Exec("INSERT INTO Track(id,path) VALUES(1,'original.mp3')"); err != nil {
				t.Fatal(err)
			}
			var candidate string
			opts := UpgradeOptions{
				KnownMedia:  func(context.Context) (map[string][]string, []string, error) { return nil, nil, nil },
				StagedAudio: func(context.Context) (*os.File, error) { return os.Open(original) },
				Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
					if tool != "fetch-track" || args[0] != "verify" {
						t.Fatalf("unverified audio reached %s %v", tool, args)
					}
					candidate = args[len(args)-1]
					return []byte(tc.response), tc.err
				},
			}
			if prepared, err := PrepareUpgrade(t.Context(), d, lib, "1", opts); prepared != nil ||
				err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("unverified audio was accepted or wrong error: %v", err)
			}
			if _, err := os.Stat(candidate); candidate == "" || !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected staged copy was retained: %v", err)
			}
		})
	}
}

func TestTrackPreparedUpgradeChecksSharedAudioBeforeAcquisition(t *testing.T) {
	d, lib, _ := createTestDB(t)
	path := filepath.Join(lib, "shared.mp3")
	if err := os.WriteFile(path, []byte("shared"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("INSERT INTO Track(id,path,title) VALUES(1,'shared.mp3','First')"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		code  string
		known MediaLookup
	}{
		{"shared", "upgrade_shared_audio", func(context.Context) (map[string][]string, []string, error) {
			physical, err := filepath.EvalSymlinks(path)
			return map[string][]string{"other library": {physical}}, nil, err
		}},
		{"unverified", "upgrade_shared_unknown", func(context.Context) (map[string][]string, []string, error) {
			return nil, []string{"unavailable library"}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := UpgradeOptions{
				KnownMedia: tc.known,
				StagedAudio: func(context.Context) (*os.File, error) {
					t.Fatal("started acquisition before verifying ownership")
					return nil, nil
				},
				Runner: func(context.Context, string, ...string) ([]byte, error) {
					t.Fatal("ran external tool before verifying ownership")
					return nil, nil
				},
			}
			prepared, err := PrepareUpgrade(t.Context(), d, lib, "1", opts)
			if prepared != nil || progress.ErrorCode(err) != tc.code {
				t.Fatalf("ownership check failed: %v", err)
			}
		})
	}
}
