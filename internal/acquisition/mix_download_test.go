package acquisition

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
)

func TestMixSelectionReportsSparsePositionsAndPreservesFailures(t *testing.T) {
	downloads := []MixDownload{
		{Track: acquire.MixTrack{Index: 3, Title: "First"}, Request: TrackRequest{Query: "First"}},
		{Track: acquire.MixTrack{Index: 9, Title: "Last"}, Request: TrackRequest{Query: "Last"}},
	}
	for _, interrupt := range []bool{false, true} {
		name := "all failed"
		if interrupt {
			name = "cancelled during first track"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var events []progress.Event
			ctx = progress.WithReporter(ctx, func(event progress.Event) {
				if event.Subphase != "" {
					events = append(events, event)
				}
			})
			service := Service{Library: t.TempDir(), Client: acquire.Client{Runner: func(ctx context.Context, _ string, args ...string) ([]byte, error) {
				for _, phase := range []string{"search", "download", "verify", "finalize"} {
					progress.Emit(ctx, progress.Event{Type: "progress", Phase: "acquire", Subphase: phase})
				}
				if interrupt {
					cancel()
					return nil, ctx.Err()
				}
				return json.Marshal(acquire.TrackResult{Status: "error", Error: "fixture source offline"})
			}}}
			report, err := service.DownloadMixSelection(ctx, &acquire.MixResult{Title: "Review"}, downloads)
			if err == nil || errors.Is(err, context.Canceled) != interrupt || report == nil {
				t.Fatalf("download = %+v, %v", report, err)
			}
			attempted := len(downloads)
			if interrupt {
				attempted = 1
			}
			phases := []string{"mix.find", "mix.download", "mix.check", "mix.working"}
			if len(events) != attempted*len(phases) || len(report.Tracks) != attempted {
				t.Fatalf("expected %d attempts, got %d tracks and %d events", attempted, len(report.Tracks), len(events))
			}
			saved, err := staging.New(service.Library).Inspect(t.Context(), report.Item.ID)
			if err != nil || saved.Status != "failed" || len(saved.Items) != attempted || saved.Error == "" || saved.ErrorCode == "" {
				t.Fatalf("retry state = %+v, %v", saved, err)
			}
			for i, track := range report.Tracks {
				if track.Status != "failed" || track.ErrorCode == "" || track.StagedID != saved.Items[i].ID || track.Index != downloads[i].Track.Index {
					t.Fatalf("unexpected failed track: %+v", track)
				}
				for j, phase := range phases {
					e := events[i*len(phases)+j]
					if e.Phase != phase || e.TrackIndex != track.Index || e.Processed == nil || *e.Processed != i || e.Total == nil || *e.Total != len(downloads) {
						t.Fatalf("track %d, expected %s at position %d of %d, got %+v", track.Index, phase, i, len(downloads), e)
					}
				}
			}
		})
	}
}
