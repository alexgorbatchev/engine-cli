package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
)

func TestCompanionFetchNeedsItsOwnApprovalAndStaysInScope(t *testing.T) {
	s, selected := testAPI(t)
	opened, err := s.openLibraryPaths([]string{selected})
	if err != nil || len(opened) != 1 {
		t.Fatal("open the fixture library", err)
	}
	opened[0].server.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		if tool != "fetch-mix" || !slices.Contains(args, "--dry-run") {
			return nil, fmt.Errorf("unexpected tool %s %v", tool, args)
		}
		target := slices.Index(args, "--progress-target")
		if target >= 0 {
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(args[target+1], "tcp://"))
			if err != nil {
				return nil, err
			}
			if err := conn.Close(); err != nil {
				return nil, err
			}
		}
		return []byte(`{"status":"preview","title":"Harbour Sessions","tracks":[{"index":1,"artist":"One","title":"Opening"}]}`), nil
	}
	for _, op := range opened[0].server.acquisitionOperations() {
		opened[0].server.operations[op.Name] = op
	}
	app, err := s.CompanionHandler(netip.MustParseAddrPort("127.0.0.1:8788"), companionTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	library := opened[0].URL
	if _, err := app.Approve(browsergrant.Access{LibraryKey: opened[0].Key, AllowFetch: true}); !errors.Is(err, browsergrant.ErrPairingDenied) {
		t.Fatal("fetching was approved without editing", err)
	}
	pair := func(access browsergrant.Access) string {
		t.Helper()
		access.LibraryKey = opened[0].Key
		code, err := app.Approve(access)
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := app.Exchange(companionTestOrigin, code, "Chrome")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	editor := pair(browsergrant.Access{AllowEdits: true})
	fetcher := pair(browsergrant.Access{AllowEdits: true, AllowFetch: true})
	submit := func(token, operation, body string) int {
		t.Helper()
		return requestWithCompanionGrant(app, token, http.MethodPost, library+"/operations/"+operation, body).Code
	}
	catalog := func(token string) map[string]operation {
		t.Helper()
		w := requestWithCompanionGrant(app, token, http.MethodGet, "/v1/operations", "")
		var listed []operation
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &listed) != nil {
			t.Fatal("read the operation catalog", w.Code, w.Body)
		}
		byName := map[string]operation{}
		for _, op := range listed {
			byName[op.Name] = op
		}
		return byName
	}
	fetching := []string{"mix.candidates", "mix.inspect", "mix.fetch", "playlist.create"}
	edits, fetches := catalog(editor), catalog(fetcher)
	for _, name := range fetching {
		if _, ok := edits[name]; ok || submit(editor, name, `{"query":"Mix","name":"Inbox"}`) != http.StatusNotFound {
			t.Fatal("an edit approval alone reached", name)
		}
		if _, ok := fetches[name]; !ok {
			t.Fatal("a fetch approval does not list", name)
		}
	}
	for operation, parameter := range map[string]string{"mix.inspect": "with_plan", "mix.fetch": "plan_token"} {
		if _, ok := fetches[operation].Parameters[parameter]; !ok {
			t.Fatalf("%s does not offer %s", operation, parameter)
		}
		if _, ok := fetches[operation].Parameters["auto_install"]; ok {
			t.Fatal("tool installation is offered by", operation)
		}
	}
	for _, name := range []string{"track.fetch", "track.candidates", "staging.import", "staging.rm", "tools.inspect"} {
		if submit(fetcher, name, `{}`) != http.StatusNotFound {
			t.Fatal("a fetch approval reached", name)
		}
	}
	for operation, body := range map[string]string{
		"mix.inspect":     `{"query":"Mix","auto_install":true}`,
		"mix.fetch":       `{"query":"Mix","candidates":{}}`,
		"mix.candidates":  `{"query":"Mix","LIBRARY":"/tmp"}`,
		"playlist.create": `{"name":"Inbox","parent":"7"}`,
	} {
		if status := submit(fetcher, operation, body); status != http.StatusBadRequest {
			t.Fatalf("%s accepted %s: %d", operation, body, status)
		}
	}
	run := func(operation, body string) map[string]any {
		t.Helper()
		w := requestWithCompanionGrant(app, fetcher, http.MethodPost, library+"/operations/"+operation, body)
		if w.Code != http.StatusAccepted {
			t.Fatal("submit approved operation", operation, w.Code, w.Body)
		}
		return awaitCompanionJob(t, app, fetcher, library, w.Header().Get("Location"))
	}
	preview := run("mix.inspect", `{"query":"Mix","with_plan":true,"auto_install":false}`)
	if preview["state"] != "succeeded" || !strings.Contains(fmt.Sprint(preview["result"]), "Harbour Sessions") {
		t.Fatal("the approved browser could not read a tracklist", preview)
	}
	created := run("playlist.create", `{"name":"Inbox","parent":""}`)
	if created["state"] != "succeeded" {
		t.Fatal("could not create the destination playlist", created)
	}
	undo := reviewRequest(t, map[string]any{"id": historyIdentity(t, created), "dry_run": true})
	if submit(editor, "library.undo", undo) != http.StatusNotFound {
		t.Fatal("another session reviewed the playlist it did not create")
	}
	review := undoReview(t, run("library.undo", undo))
	applied := run("library.undo", reviewRequest(t, map[string]any{"id": historyIdentity(t, created), "plan_token": review.PlanToken}))
	if applied["state"] != "succeeded" {
		t.Fatal("could not undo the session's own playlist", applied)
	}
	redoReview := undoReview(t, run("library.undo", reviewRequest(t, map[string]any{"id": historyIdentity(t, applied), "dry_run": true})))
	redone := run("library.undo", reviewRequest(t, map[string]any{"id": historyIdentity(t, applied), "plan_token": redoReview.PlanToken}))
	if redone["state"] != "succeeded" {
		t.Fatal("could not redo the session's own undo", redone)
	}
}

func TestCompanionBrowsingOpensPlaylists(t *testing.T) {
	s, selected := testAPI(t)
	opened, err := s.openLibraryPaths([]string{selected})
	if err != nil || len(opened) != 1 {
		t.Fatal("open the fixture library", err)
	}
	app, err := s.CompanionHandler(netip.MustParseAddrPort("127.0.0.1:8788"), companionTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	_, token := approveCompanionLibrary(t, app, opened[0].Key, false)
	library := opened[0].URL
	for operation, body := range map[string]string{
		"playlist.inspect": `{"ids":[1]}`,
		"smartlist.get":    `{"uuid":"missing","time_zone":"UTC"}`,
		"smartlist.tracks": `{"uuid":"missing"}`,
	} {
		w := requestWithCompanionGrant(app, token, http.MethodPost, library+"/operations/"+operation, body)
		if w.Code != http.StatusAccepted {
			t.Fatal("a paired browser could not open a playlist with", operation, w.Code, w.Body)
		}
		awaitCompanionJob(t, app, token, library, w.Header().Get("Location"))
		w = requestWithCompanionGrant(app, token, http.MethodPost, library+"/operations/"+operation, `{"LIBRARY":"/tmp"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatal("an unapproved input reached", operation, w.Code)
		}
	}
}
