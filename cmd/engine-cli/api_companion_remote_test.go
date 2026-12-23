package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompanionRemoteControl(t *testing.T) {
	held := make(chan struct{})
	reached := make(chan struct{}, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/device/v1/") {
		case "challenge":
			_, _ = io.WriteString(w, `{"challenge":"once"}`)
		case "enrollments":
			_, _ = io.WriteString(w, `{"enrollment_id":"e","code":"ABCD 1234","expires_at":"2026-12-23T12:00:00Z"}`)
		case "enrollments/status":
			reached <- struct{}{}
			<-held
		}
	}))
	t.Cleanup(func() { close(held); service.Close() })
	library := createTestLibrary(t)
	controlIn, commands := io.Pipe()
	responses, controlOut := io.Pipe()
	command := newAPICommand()
	command.SetArgs([]string{"companion", "remote", "--origin", service.URL, "--library", library, "--state-db", filepath.Join(t.TempDir(), "state.db")})
	command.SetIn(controlIn)
	command.SetOut(controlOut)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := command.ExecuteContext(ctx)
		_ = controlOut.CloseWithError(err)
		done <- err
	}()
	local := json.NewDecoder(responses)
	var ready struct {
		Event, Name string
		Libraries   []remoteLibrary
	}
	if err := local.Decode(&ready); err != nil || ready.Event != "ready" || ready.Name == "" || len(ready.Libraries) != 1 || ready.Libraries[0].Name == "" {
		t.Fatal(ready, err)
	}
	key := ready.Libraries[0].Key
	for _, step := range []struct{ request, want string }{
		{`{`, `"error":"invalid_request"`},
		{`{"action":"anything"}`, `"error":"unknown_action"`},
		{`{"action":"status"}`, `"state":"off"`},
		{`{"action":"enroll"}`, `"code":"ABCD 1234"`},
		{`{"action":"approve","account_id":"a","libraries":[{"key":"other"}]}`, `"error":"library_not_offered"`},
		{`{"action":"approve","account_id":"a","libraries":[{"key":"` + key + `"},{"key":"` + key + `"}]}`, `"error":"library_not_offered"`},
		{`{"action":"approve","account_id":"a","libraries":[{"key":"` + key + `"}]}`, `"error":"enrollment_account_changed"`},
		{`{"action":"libraries","libraries":[]}`, `"error":"device_not_enrolled"`},
		{`{"action":"cancel"}`, `"cancelled":true`},
		{`{"action":"remove"}`, `"removed":true`},
		{`{"action":"enroll","name":"Studio"}`, `"browser_url":"` + service.URL + `/remote/enroll#code=ABCD+1234"`},
	} {
		if _, err := io.WriteString(commands, step.request+"\n"); err != nil {
			t.Fatal(err)
		}
		var reply json.RawMessage
		if err := local.Decode(&reply); err != nil || !strings.Contains(string(reply), step.want) {
			t.Fatalf("%s answered %s, %v", step.request, reply, err)
		}
	}
	// Quitting the desktop must not wait for a service that does not answer.
	if _, err := io.WriteString(commands, `{"action":"poll"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	<-reached
	_ = commands.Close()
	go func() { _, _ = io.Copy(io.Discard, responses) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing the control pipe did not stop a waiting request")
	}
}

func TestCompanionRemoteRefusesUnsafeSetup(t *testing.T) {
	for _, args := range [][]string{
		{"--origin", "https://music.example.com"},
		{"--origin", "http://music.example.com", "--library", t.TempDir()},
		{"--origin", "https://music.example.com", "--library", filepath.Join(t.TempDir(), "missing")},
	} {
		command := newAPICommand()
		command.SetArgs(append([]string{"companion", "remote", "--state-db", filepath.Join(t.TempDir(), "state.db")}, args...))
		command.SetIn(strings.NewReader(""))
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		if err := command.Execute(); err == nil {
			t.Error("accepted", args)
		}
	}
}
