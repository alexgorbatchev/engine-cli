package state

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// writeOlderStore writes the store exactly as a binary without the request
// tables leaves it, with one library, then runs extra on it.
func writeOlderStore(t *testing.T, path, extra string) {
	t.Helper()
	older, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = older.Exec(`CREATE TABLE libraries(path TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', hidden INTEGER NOT NULL DEFAULT 0 CHECK(hidden IN (0,1)), retired INTEGER NOT NULL DEFAULT 0 CHECK(retired IN (0,1))) STRICT;
		INSERT INTO libraries(path, name, hidden) VALUES('/music/library', 'Evening sets', 1);
		PRAGMA application_id=1162757971; PRAGMA user_version=1;` + extra); err != nil {
		t.Fatal(err)
	}
	if err = older.Close(); err != nil {
		t.Fatal(err)
	}
}

// requestTables counts the request tables in the file, read without Open so
// that counting them cannot add them.
func requestTables(t *testing.T, path string) (tables int) {
	t.Helper()
	database, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err = database.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('request_epochs','requests')").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	return tables
}

func TestAStoreThatCannotTakeTheRequestTablesOpensAsBefore(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	// An index of this name makes the tables impossible to create and leaves
	// everything a version without them does untouched.
	writeOlderStore(t, path, "CREATE INDEX request_epochs ON libraries(name)")
	store := openFence(t, path)

	library := Library{Path: "/music/library", Name: "Evening sets", Hidden: true}
	if libraries, err := store.List(ctx); err != nil || len(libraries) != 1 || libraries[0] != library {
		t.Fatalf("the libraries of a store without the request tables: %+v %v", libraries, err)
	}
	renamed := "Morning sets"
	if err := store.Update(ctx, library.Path, &renamed, nil); err != nil {
		t.Fatalf("a change to a store without the request tables: %v", err)
	}

	// Every request function fails, and none reports an outcome.
	epoch := RequestEpoch{1}
	id := fenceID(epoch, 1)
	for name, call := range map[string]func() (told bool, err error){
		"start": func() (bool, error) {
			started, err := store.StartEpoch(ctx, fenceStart)
			return started != RequestEpoch{}, err
		},
		"replace": func() (bool, error) {
			replacement, replaced, err := store.ReplaceEpoch(ctx, epoch, fenceStart)
			return replaced || replacement != RequestEpoch{}, err
		},
		"seal": func() (bool, error) { return store.SealEpoch(ctx, epoch, fenceStart) },
		"admit": func() (bool, error) {
			result, err := store.Admit(ctx, Admission{Epoch: epoch, ID: id, JobID: "job", Now: fenceStart})
			return result != AdmitResult{}, err
		},
		"close": func() (bool, error) {
			result, err := store.CloseRequest(ctx, epoch, id, fenceStart)
			return result != CloseResult{}, err
		},
		"abandon": func() (bool, error) { return store.AbandonAdmission(ctx, id, "job") },
		"finish": func() (bool, error) {
			return store.FinishRequest(ctx, id, "job", RequestEnd{State: RequestSucceeded})
		},
		"read": func() (bool, error) {
			_, found, err := store.Request(ctx, id)
			return found, err
		},
	} {
		if told, err := call(); err == nil || told {
			t.Errorf("%s without the request tables: told %v, error %v", name, told, err)
		}
	}
	if tables := requestTables(t, path); tables != 0 {
		t.Fatalf("%d request tables after calls that failed", tables)
	}
	if libraries, err := store.List(ctx); err != nil || len(libraries) != 1 || libraries[0].Name != renamed {
		t.Fatalf("the libraries after failed request calls: %+v %v", libraries, err)
	}

	// The obstacle gone, the next request call makes the tables in its own
	// transaction: with it when it fails, and for good when it commits.
	if _, err := store.database.Exec("DROP INDEX request_epochs"); err != nil {
		t.Fatal(err)
	}
	fault := errors.New("injected before the commit")
	store.InjectRequestFault(func(point RequestFault) error {
		if point.Phase == FaultBeforeCommit {
			return fault
		}
		return nil
	})
	if _, err := store.StartEpoch(ctx, fenceStart); !errors.Is(err, fault) {
		t.Fatalf("a start that fails before its commit: %v", err)
	}
	if tables := requestTables(t, path); tables != 0 {
		t.Fatalf("%d request tables outlived the transaction that made them", tables)
	}
	store.InjectRequestFault(nil)
	own := startEpoch(t, store, fenceStart)
	if result := admit(t, store, own, fenceID(own, 1), "job"); result.Outcome != AdmitGranted {
		t.Fatalf("an admission once the tables exist: %+v", result)
	}
	var version int
	if err := store.database.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion || requestTables(t, path) != 2 {
		t.Fatalf("schema version %d with %d request tables: %v", version, requestTables(t, path), err)
	}
}
