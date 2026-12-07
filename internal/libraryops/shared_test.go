package libraryops

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/state"
)

func TestSharedWithFindsOtherLibrariesUsingAFile(t *testing.T) {
	ctx := context.Background()
	media := filepath.Join(t.TempDir(), "song.mp3")
	if err := os.WriteFile(media, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(t.TempDir(), "other.mp3")
	self, peer, other := fixture(t, media), fixture(t, media), fixture(t, unrelated)
	broken := t.TempDir()
	known := []Library{{Path: self}, {Path: peer, Name: "Peer"}, {Path: other}, {Path: broken}, {Path: peer}}
	shared, unavailable, err := SharedWith(ctx, media, self, known)
	if err != nil || len(shared) != 1 || shared[0].Path != mediaPath("", peer) || len(unavailable) != 1 || unavailable[0].Path != mediaPath("", broken) {
		t.Fatalf("shared=%+v unavailable=%+v err=%v", shared, unavailable, err)
	}
	files, unread, err := MediaByLibrary(ctx, self, known)
	want := map[string][]string{mediaPath("", peer): {media}, mediaPath("", other): {unrelated}}
	if err != nil || !reflect.DeepEqual(files, want) || !reflect.DeepEqual(unread, []string{mediaPath("", broken)}) {
		t.Fatalf("files=%v unread=%v err=%v", files, unread, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := SharedWith(cancelled, media, self, known); err == nil {
		t.Fatal("ignored cancellation")
	}
	if _, _, err := MediaByLibrary(cancelled, self, known); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestSharedWithReadsCommittedPeerPathsFromWAL(t *testing.T) {
	ctx := t.Context()
	oldPath := filepath.Join(t.TempDir(), "old.mp3")
	newPath := filepath.Join(t.TempDir(), "new.mp3")
	peer := fixture(t, oldPath)
	d, err := collection(ctx, peer, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	var mode string
	if err := d.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("enabling WAL: mode=%q err=%v", mode, err)
	}
	if _, err := d.ExecContext(ctx, "UPDATE Track SET path=? WHERE id=1", newPath); err != nil {
		t.Fatal(err)
	}
	// Keep the writer open so a second change remains uncommitted during the peer read.
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE Track SET path=? WHERE id=1", oldPath); err != nil {
		t.Fatal(err)
	}

	files, unavailable, err := MediaByLibrary(ctx, t.TempDir(), []Library{{Path: peer}})
	want := map[string][]string{mediaPath("", peer): {newPath}}
	if err != nil || len(unavailable) != 0 || !reflect.DeepEqual(files, want) {
		t.Fatalf("peer snapshot files=%v unavailable=%v err=%v, want %v", files, unavailable, err, want)
	}
}

func TestKnownSkipsRetiredLibrariesAndKeepsHiddenOnes(t *testing.T) {
	got := Known([]state.Library{{Path: "/a", Name: "A"}, {Path: "/hidden", Hidden: true}, {Path: "/moved", Hidden: true, Retired: true}})
	if want := []Library{{Path: "/a", Name: "A"}, {Path: "/hidden"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("known %+v, want %+v", got, want)
	}
}
