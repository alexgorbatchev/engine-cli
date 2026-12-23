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

	"github.com/coder/websocket"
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

// The whole path a phone uses: approval through the control pipe, then requests over the laptop's own connection.
func TestCompanionRemoteAnswersOnlyApprovedRequests(t *testing.T) {
	laptops := make(chan *websocket.Conn, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/device/v1/") {
		case "challenge":
			_, _ = io.WriteString(w, `{"challenge":"once"}`)
		case "enrollments":
			_, _ = io.WriteString(w, `{"enrollment_id":"e","code":"ABCD 1234","expires_at":"2026-12-23T12:00:00Z"}`)
		case "enrollments/status":
			_, _ = io.WriteString(w, `{"state":"claimed","account":{"id":"a"}}`)
		case "enrollments/approve":
			_, _ = io.WriteString(w, `{"device_id":"d"}`)
		case "self":
			_, _ = io.WriteString(w, `{"device_id":"d","name":"Studio","account":{"id":"a"},"libraries":[]}`)
		case "libraries":
			_, _ = io.WriteString(w, `{}`)
		case "connect":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			laptops <- conn
		}
	}))
	t.Cleanup(service.Close)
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
	var ready struct{ Libraries []remoteLibrary }
	if err := local.Decode(&ready); err != nil || len(ready.Libraries) != 1 {
		t.Fatal(ready, err)
	}
	key := ready.Libraries[0].Key
	control := func(request, want string) {
		t.Helper()
		if _, err := io.WriteString(commands, request+"\n"); err != nil {
			t.Fatal(err)
		}
		var reply json.RawMessage
		if err := local.Decode(&reply); err != nil || !strings.Contains(string(reply), want) {
			t.Fatalf("%s answered %s, %v", request, reply, err)
		}
	}
	control(`{"action":"enroll"}`, `ABCD 1234`)
	control(`{"action":"poll"}`, `"state":"claimed"`)
	control(`{"action":"approve","account_id":"a","libraries":[{"key":"`+key+`"}]}`, `"state":"on"`)
	var laptop *websocket.Conn
	select {
	case laptop = <-laptops:
	case <-ctx.Done():
		t.Fatal("an approved laptop did not connect")
	}
	defer laptop.CloseNow()
	number := byte(0)
	ask := func(method, path, body string) (status int, answer string) {
		t.Helper()
		number++
		request, _ := json.Marshal(map[string]any{"method": method, "path": path, "library": key, "session": "browser-1", "headers": map[string]string{"Content-Type": "application/json"}, "body": body})
		if err := laptop.Write(ctx, websocket.MessageBinary, append([]byte{1, 0, 0, 0, number}, request...)); err != nil {
			t.Fatal(err)
		}
		for {
			_, frame, err := laptop.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			switch frame[0] {
			case 2:
				var response struct{ Status int }
				_ = json.Unmarshal(frame[5:], &response)
				status = response.Status
			case 3:
				answer += string(frame[5:])
			default:
				return status, answer
			}
		}
	}
	if status, answer := ask(http.MethodGet, "/v1/libraries", ""); status != http.StatusOK || !strings.Contains(answer, key) {
		t.Fatal(status, answer)
	}
	if status, answer := ask(http.MethodPost, "/v1/libraries/"+key+"/operations/track.update", `{"identifier":"1","rating_stars":4}`); status != http.StatusNotFound {
		t.Fatal("a read-only approval accepted an edit", status, answer)
	}
	// Quitting the desktop ends the connection and the process.
	_ = commands.Close()
	go func() { _, _ = io.Copy(io.Discard, responses) }()
	if _, _, err := laptop.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("the connection outlived the desktop", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("the process kept running")
	}
}

func TestCompanionRemoteRefusesUnsafeSetup(t *testing.T) {
	for _, args := range [][]string{
		{"--origin", "https://music.example.com"},
		{"--origin", "http://music.example.com", "--library", t.TempDir()},
		{"--origin", "https://music.example.com", "--library", filepath.Join(t.TempDir(), "missing")},
		{"--origin", "https://music.example.com", "--library", createTestLibrary(t), "--ffmpeg", "ffmpeg"},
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
