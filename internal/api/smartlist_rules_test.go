package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/smartlist"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
)

const createRulesBody = `{"title":"House picks","parent_id":0,"match":"all","rules":[{"filter":"title","condition":"contains","value":"house"}],"time_zone":"UTC"}`

func TestSmartlistRulesOperationsAndUndo(t *testing.T) {
	s, lib := testAPI(t)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := d.Exec(`INSERT INTO Smartlist(listUuid,title,parentPlaylistPath,nextPlaylistPath,nextListUuid,rules) VALUES('native-null','Existing',NULL,NULL,NULL,'opaque')`); err != nil {
		t.Fatal(err)
	}
	before := mixedNativeState(t, d)
	catalog := runAPIJob(t, s, "smartlist.catalog", "{}")["result"].(map[string]any)
	if len(catalog["filters"].([]any)) != 15 || catalog["max_rules"] != float64(8) {
		t.Fatalf("catalog %#v", catalog)
	}
	created := runAPIJob(t, s, "smartlist.create", createRulesBody)
	assertSmartlistHistory(t, s, created, "House picks", "", false)
	id := created["result"].(map[string]any)["uuid"].(string)
	saved := mixedNativeState(t, d)
	getBody, _ := json.Marshal(map[string]string{"uuid": id, "time_zone": "UTC"})
	got := runAPIJob(t, s, "smartlist.get", string(getBody))["result"].(map[string]any)
	if got["title"] != "House picks" || got["read_only"] != false || got["revision"] == "" {
		t.Fatalf("get %#v", got)
	}
	update := smartlist.UpdateOptions{UUID: id, Title: "Techno picks", Revision: got["revision"].(string), Document: smartlist.Document{Match: "one", TimeZone: "UTC", Rules: []smartlist.Rule{{Filter: "genre", Condition: "equal", Value: "Techno"}}}}
	body, err := json.Marshal(update)
	if err != nil {
		t.Fatal(err)
	}
	updated := runAPIJob(t, s, "smartlist.update", string(body))
	assertSmartlistHistory(t, s, updated, "Techno picks", "House picks", true)
	if updated["result"].(map[string]any)["uuid"] != id {
		t.Fatal("update lost identity")
	}
	read := runAPIJob(t, s, "smartlist.get", string(getBody))["result"].(map[string]any)
	if read["title"] != "Techno picks" || read["match"] != "one" {
		t.Fatalf("update unreadable %#v", read)
	}
	_, _, err = s.RunOperation(t.Context(), "smartlist.update", body)
	if progress.ErrorCode(err) != "smartlist_changed" {
		t.Fatalf("stale update: %v", err)
	}
	runAPIJob(t, s, "library.undo", `{"id":"`+updated["history_id"].(string)+`"}`)
	if after := mixedNativeState(t, d); after != saved {
		t.Fatalf("update Undo mismatch %s != %s", after, saved)
	}
	runAPIJob(t, s, "library.undo", `{"id":"`+created["history_id"].(string)+`"}`)
	if after := mixedNativeState(t, d); after != before {
		t.Fatalf("create Undo mismatch %s != %s", after, before)
	}
	var preserved bool
	if err := d.QueryRow(`SELECT parentPlaylistPath IS NULL AND nextPlaylistPath IS NULL AND nextListUuid IS NULL AND rules='opaque' FROM Smartlist WHERE listUuid='native-null'`).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("Undo changed native NULL terminal: %v %v", preserved, err)
	}

}

func TestRefusedSmartlistRuleIsNamedInTheFailedJob(t *testing.T) {
	s, _ := testAPI(t)
	body := `{"title":"Bad year","parent_id":0,"match":"all","rules":[{"filter":"genre","condition":"equal","value":"House"},{"filter":"year","condition":"greater","value":"1e3"}],"time_zone":"UTC"}`
	w := requestAPI(t, s, http.MethodPost, "/v1/operations/smartlist.create", body)
	if w.Code != http.StatusAccepted {
		t.Fatalf("submit status=%d body=%s", w.Code, w.Body)
	}
	var accepted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	job := awaitAPIJob(t, s, accepted.ID)
	failure, _ := job["error"].(map[string]any)
	if job["state"] != "failed" || failure["code"] != "smartlist_rules_invalid" || job["history_id"] != nil && job["history_id"] != "" {
		t.Fatalf("job %#v", job)
	}
	result, _ := job["result"].(map[string]any)
	want := map[string]any{"invalid_rule": map[string]any{"index": float64(1), "field": "value", "reason": "whole_number"}}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("result %#v", job["result"])
	}
	id := runAPIJob(t, s, "smartlist.create", createRulesBody)["result"].(map[string]any)["uuid"].(string)
	getBody, _ := json.Marshal(map[string]string{"uuid": id, "time_zone": "UTC"})
	revision := runAPIJob(t, s, "smartlist.get", string(getBody))["result"].(map[string]any)["revision"].(string)
	update, err := json.Marshal(smartlist.UpdateOptions{UUID: id, Title: "House picks", Revision: revision, Document: smartlist.Document{Match: "all", TimeZone: "UTC", Rules: []smartlist.Rule{{Filter: "bpm", Condition: "range", Value: "140", Upper: "120"}}}})
	if err != nil {
		t.Fatal(err)
	}
	refused, history, err := s.RunOperation(t.Context(), "smartlist.update", update)
	if progress.ErrorCode(err) != "smartlist_rules_invalid" || history != "" {
		t.Fatalf("update: history=%q err=%v", history, err)
	}
	if got := toJSONMap(t, refused); !reflect.DeepEqual(got, map[string]any{"invalid_rule": map[string]any{"index": float64(0), "field": "upper", "reason": "range_order"}}) {
		t.Fatalf("update result %#v", got)
	}
}

func toJSONMap(t *testing.T, value any) map[string]any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSmartlistRulesWritesRespectDesktopProtection(t *testing.T) {
	s, _ := testAPI(t)
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	for _, test := range []struct{ operation, body string }{{"smartlist.create", createRulesBody}, {"smartlist.update", `{"uuid":"saved","title":"Changed","revision":"rev","match":"all","rules":[{"filter":"title","condition":"contains","value":"house"}]}`}} {
		_, history, err := s.RunOperation(t.Context(), test.operation, json.RawMessage(test.body))
		if progress.ErrorCode(err) != "engine_desktop_running" || history != "" {
			t.Fatalf("%s bypassed protection: history=%q err=%v", test.operation, history, err)
		}
	}
}

func TestSmartlistTracksReadCurrentCollectionWithoutWriting(t *testing.T) {
	s, lib := testAPI(t)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := d.Exec(`UPDATE Track SET title='House music' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	id, err := smartlist.Create(t.Context(), d, smartlist.CreateOptions{Title: "House", Document: smartlist.Document{Match: "all", Rules: []smartlist.Rule{{Filter: "title", Condition: "contains", Value: "house"}}}})
	if err != nil {
		t.Fatal(err)
	}
	before := mixedNativeState(t, d)
	body, _ := json.Marshal(map[string]string{"uuid": id})
	got := runAPIJob(t, s, "smartlist.tracks", string(body))["result"].([]any)
	all := runAPIJob(t, s, "track.list", `{}`)["result"].([]any)
	if !reflect.DeepEqual(got, all) {
		t.Fatalf("listing fields differ: %v / %v", got, all)
	}
	if !reflect.DeepEqual(before, mixedNativeState(t, d)) {
		t.Fatal("read changed native rows")
	}
	runAPIJob(t, s, "track.update", `{"identifier":"1","title":"Techno"}`)
	got = runAPIJob(t, s, "smartlist.tracks", string(body))["result"].([]any)
	if len(got) != 0 {
		t.Fatalf("stale matches %v", got)
	}
	if _, err := d.Exec(`UPDATE Smartlist SET rules='{"rv":99}' WHERE listUuid=?`, id); err != nil {
		t.Fatal(err)
	}
	failed := awaitAPIJob(t, s, submitAPIJob(t, s, "smartlist.tracks", string(body)))
	if failed["state"] != "failed" || failed["error"].(map[string]any)["code"] != "smartlist_rules_unsupported" {
		t.Fatalf("unsupported result %v", failed)
	}
}

func TestSmartlistPreviewMatchesTheRulesThatWouldBeSaved(t *testing.T) {
	s, lib := testAPI(t)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`UPDATE Track SET title='House music', artist='Ana', length=217, bpmAnalyzed=121.5, key=7 WHERE id=1;
		INSERT INTO Track (id,title,bpm,length) VALUES (2,'Techno',132,300)`); err != nil {
		t.Fatal(err)
	}
	doc := smartlist.Document{Match: "all", Rules: []smartlist.Rule{
		{Filter: "title", Condition: "contains", Value: "house"},
		{Filter: "artist", Condition: "contains", Value: "ana"},
	}}
	id, err := smartlist.Create(t.Context(), d, smartlist.CreateOptions{Title: "House", Document: doc})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := smartlist.Get(t.Context(), d, id, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	before := mixedNativeState(t, d)
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	check := func(opts smartlist.PreviewOptions) map[string]any {
		t.Helper()
		body, err := json.Marshal(opts)
		if err != nil {
			t.Fatal(err)
		}
		result := requestAPI(t, s, http.MethodPost, "/v1/smartlists/preview", string(body))
		return decodeRequestResponse[map[string]any](t, result, http.StatusOK)
	}
	result := check(smartlist.PreviewOptions{Document: doc})
	if result["track_count"] != float64(1) || result["library_count"] != float64(2) || result["total_seconds"] != float64(217) ||
		!reflect.DeepEqual(result["rule_counts"], []any{float64(1), float64(1)}) {
		t.Fatalf("new rules preview %v", result)
	}
	sample := result["sample"].([]any)
	if !reflect.DeepEqual(sample, []any{map[string]any{
		"id": float64(1), "title": "House music", "artist": "Ana", "bpm": 121.5, "key": float64(7),
	}}) {
		t.Fatalf("preview sample %v", sample)
	}
	if persisted := check(smartlist.PreviewOptions{UUID: id}); !reflect.DeepEqual(persisted, result) {
		t.Fatalf("saved rules count differs: %v", persisted)
	}
	saved.Rules[1].Value = "other artist"
	draft := check(smartlist.PreviewOptions{UUID: id, Revision: saved.Revision, Document: saved.Document})
	if draft["track_count"] != float64(0) || !reflect.DeepEqual(draft["rule_counts"], []any{float64(1), float64(0)}) {
		t.Fatalf("edited rules preview %v", draft)
	}
	doc.Match = "one"
	doc.Rules[1] = smartlist.Rule{Filter: "title", Condition: "contains", Value: "techno"}
	either := check(smartlist.PreviewOptions{Document: doc})
	if either["track_count"] != float64(2) || either["total_seconds"] != float64(517) ||
		!reflect.DeepEqual(either["rule_counts"], []any{float64(1), float64(2)}) {
		t.Fatalf("any-rule preview %v", either)
	}
	stale, err := json.Marshal(smartlist.PreviewOptions{UUID: id, Revision: "stale", Document: saved.Document})
	if err != nil {
		t.Fatal(err)
	}
	response := requestAPI(t, s, http.MethodPost, "/v1/smartlists/preview", string(stale))
	failed := decodeRequestResponse[map[string]any](t, response, http.StatusConflict)
	if failed["error"].(map[string]any)["code"] != "smartlist_changed" {
		t.Fatalf("stale preview %v", failed)
	}
	if len(s.jobs) != 0 || !reflect.DeepEqual(before, mixedNativeState(t, d)) {
		t.Fatal("preview created jobs or changed native rows")
	}
}
