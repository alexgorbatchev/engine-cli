package state

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// olderBinary names an engine-cli executable built from a revision without the
// request tables. The test below needs a real one, so it runs only when the
// variable is set:
//
//	ENGINE_CLI_OLDER_BINARY=/path/to/engine-cli go test ./internal/state -run OlderBinary
const olderBinary = "ENGINE_CLI_OLDER_BINARY"

func TestAnOlderBinarySharesTheStoreWithTheRequestTables(t *testing.T) {
	binary := os.Getenv(olderBinary)
	if binary == "" {
		t.Skip("set " + olderBinary + " to an engine-cli built without the request tables")
	}
	ctx := context.Background()
	older := func(t *testing.T, path string, arguments ...string) []Library {
		t.Helper()
		command := exec.Command(binary, append(arguments, "--state-db", path, "--json")...)
		// The older binary must not find another state store or library.
		home := t.TempDir()
		command.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "XDG_STATE_HOME="+home, "AGENT=1")
		output, err := command.Output()
		if err != nil {
			t.Fatalf("older binary %v: %v\n%s", arguments, err, output)
		}
		var libraries []Library
		if err = json.Unmarshal(output, &libraries); err != nil {
			t.Fatalf("older binary %v printed %s: %v", arguments, output, err)
		}
		return libraries
	}
	library := filepath.Join(t.TempDir(), "library")

	t.Run("this version first", func(t *testing.T) {
		path := fencePath(t)
		store := openFence(t, path)
		if err := store.Remember(ctx, library); err != nil {
			t.Fatal(err)
		}
		epoch := startEpoch(t, store, fenceStart)
		admitted, closed := fenceID(epoch, 1), fenceID(epoch, 2)
		admit(t, store, epoch, admitted, "job-1")
		closeRequest(t, store, epoch, closed)
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		if listed := older(t, path, "library", "preferences", "list"); len(listed) != 1 || listed[0].Path != library {
			t.Fatalf("the older binary listed %+v", listed)
		}
		older(t, path, "library", "preferences", "update", library, "--name", "Named by the older binary")

		store = openFence(t, path)
		libraries, err := store.List(ctx)
		if err != nil || len(libraries) != 1 || libraries[0].Name != "Named by the older binary" {
			t.Fatalf("the older binary's change: %+v %v", libraries, err)
		}
		if request, found := storedRequest(t, store, admitted); !found || request != (Request{ID: admitted, State: RequestAdmitted, JobID: "job-1"}) {
			t.Fatalf("the admitted row after the older binary: %+v %v", request, found)
		}
		if request, found := storedRequest(t, store, closed); !found || request.State != RequestClosed {
			t.Fatalf("the closed row after the older binary: %+v %v", request, found)
		}
		if row, found := storedEpoch(t, store, epoch); !found || row.sealed.Valid || row.rows != 2 {
			t.Fatalf("the epoch after the older binary: %+v %v", row, found)
		}
		if result := admit(t, store, epoch, fenceID(epoch, 3), "job-3"); result.Outcome != AdmitGranted {
			t.Fatalf("an admission after the older binary: %+v", result)
		}
	})

	t.Run("the older binary first", func(t *testing.T) {
		path := fencePath(t)
		older(t, path, "library", "preferences", "update", library, "--name", "Created by the older binary")

		store := openFence(t, path)
		libraries, err := store.List(ctx)
		if err != nil || len(libraries) != 1 || libraries[0].Name != "Created by the older binary" {
			t.Fatalf("the older binary's store: %+v %v", libraries, err)
		}
		epoch := startEpoch(t, store, fenceStart)
		if result := admit(t, store, epoch, fenceID(epoch, 1), "job-1"); result.Outcome != AdmitGranted {
			t.Fatalf("an admission in the older binary's store: %+v", result)
		}
		if err = store.Close(); err != nil {
			t.Fatal(err)
		}
		if listed := older(t, path, "library", "preferences", "list"); len(listed) != 1 || listed[0].Name != "Created by the older binary" {
			t.Fatalf("the older binary after this version: %+v", listed)
		}
	})
}
