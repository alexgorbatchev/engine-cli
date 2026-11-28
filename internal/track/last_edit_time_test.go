package track

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/db"
)

// pinMetadataEditClock makes metadata saves store a known lastEditTime.
func pinMetadataEditClock(t *testing.T, at time.Time) {
	t.Helper()
	previous := metadataEditClock
	metadataEditClock = func() time.Time { return at }
	t.Cleanup(func() { metadataEditClock = previous })
}

// A Track info save stores its time with milliseconds. When they end in zero
// (".120Z"), the file tags write that follows must still match the row it read.
func TestFileTagsWriteAfterTrackInfoSaveEndingInZeroMilliseconds(t *testing.T) {
	d, lib, _ := createTestDB(t)
	ctx := context.Background()
	original := filepath.Join(lib, "original.mp3")
	if err := os.WriteFile(original, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO Track(id,title,artist,path) VALUES(1,'Old','Artist','original.mp3')`); err != nil {
		t.Fatal(err)
	}
	pinMetadataEditClock(t, time.Date(2026, 11, 27, 10, 0, 0, 120_000_000, time.UTC))
	if _, err := EditMetadata(ctx, d, MetadataEdit{Identifier: "1", MetadataFields: MetadataFields{Title: new("Edited")}}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := d.QueryRow(`SELECT CAST(lastEditTime AS TEXT) FROM Track WHERE id=1`).Scan(&stored); err != nil || stored != "2026-11-27T10:00:00.120Z" {
		t.Fatalf("stored lastEditTime = %q, %v", stored, err)
	}
	runner := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "tag-track":
			var work string
			for i, a := range args {
				if a == "--out-dir" {
					work = args[i+1]
				}
			}
			output := filepath.Join(work, "tagged.mp3")
			if err := os.WriteFile(output, []byte("tagged"), 0600); err != nil {
				t.Fatal(err)
			}
			return json.Marshal(acquire.TagResult{Status: "success", Results: []acquire.TagFile{{Status: "success", OutputFile: output}}})
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"duration":"180","bit_rate":"320000","tags":{"title":"Tagged","artist":"Artist"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		default:
			t.Fatalf("unexpected command %s", name)
			return nil, nil
		}
	}
	if _, err := UpdateFileTags(ctx, d, lib, "1", FileTagOptions{Options: acquire.TagOptions{Title: new("Tagged")}, Runner: runner}); err != nil {
		t.Fatalf("file tags write after the Track info save: %v", err)
	}
	tagged, err := db.GetTrackByID(ctx, d, 1)
	if err != nil || tagged.Title.String != "Tagged" || tagged.LastEditTime.String == stored {
		t.Fatalf("track=%+v error=%v", tagged, err)
	}
}

// Reviews bind the stored edit time, so a row whose stored text changes is
// reviewed again even when both texts name the same instant.
func TestReviewsBindTheStoredLastEditTime(t *testing.T) {
	d, _, _ := createTestDB(t)
	ctx := context.Background()
	if _, err := d.Exec(`INSERT INTO Track(id,title,path,lastEditTime) VALUES(1,'before','one.mp3','2026-11-27T10:00:00.120Z')`); err != nil {
		t.Fatal(err)
	}
	tokens := func() (string, string) {
		t.Helper()
		batch, err := PreviewMetadataBatch(ctx, d, BatchMetadataEdit{Identifiers: []string{"1"}, MetadataFields: MetadataFields{Title: new("after")}})
		if err != nil {
			t.Fatal(err)
		}
		transform, err := PreviewFindReplace(ctx, d, FindReplaceOptions{Identifiers: []string{"1"}, Fields: []string{"title"}, Find: "before", Replacement: new("after")})
		if err != nil {
			t.Fatal(err)
		}
		return batch.PlanToken, transform.PlanToken
	}
	batch, transform := tokens()
	if _, err := d.Exec(`UPDATE Track SET lastEditTime='2026-11-27T10:00:00.12Z' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if batchAfter, transformAfter := tokens(); batchAfter == batch || transformAfter == transform {
		t.Fatalf("reviews ignored the stored edit time: batch %v, find/replace %v", batchAfter == batch, transformAfter == transform)
	}
}
