package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAMissingLibraryDriveIsNamedAndWorksAgainWhenItReturns(t *testing.T) {
	s, library := testAPI(t)
	parked := filepath.Join(t.TempDir(), "drive")
	if err := os.Rename(library, parked); err != nil {
		t.Fatal(err)
	}
	for operation, body := range map[string]string{
		"track.list":   `{}`,
		"track.update": `{"identifier":"1","rating_stars":4}`,
		"library.undo": `{"dry_run":true}`,
	} {
		if job := submittedJob(t, s, operation, body); !strings.Contains(fmt.Sprint(job["error"]), "library_unavailable") {
			t.Errorf("%s reported %v", operation, job["error"])
		}
	}
	// A folder left at the mount point would keep the drive from returning to it.
	if _, err := os.Stat(library); !os.IsNotExist(err) {
		t.Fatal("a refused operation recreated the library folder", err)
	}
	if err := os.Rename(parked, library); err != nil {
		t.Fatal(err)
	}
	if w := requestAPI(t, s, http.MethodGet, "/v1/tracks/1", ""); w.Code != http.StatusOK {
		t.Fatal("the returned library is not readable", w.Code)
	}
	runAPIJob(t, s, "track.list", `{}`)
}

func submittedJob(t *testing.T, s *Server, operation, body string) map[string]any {
	t.Helper()
	w := requestAPI(t, s, http.MethodPost, "/v1/operations/"+operation, body)
	var accepted Job
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil || w.Code != http.StatusAccepted {
		t.Fatal(operation, w.Code, err)
	}
	return awaitAPIJob(t, s, accepted.ID)
}
