package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/api"
)

func TestCompanionCommandUsesLocalControlAndClosesWithItsParent(t *testing.T) {
	const origin = "https://music.example.com"
	library := createTestLibrary(t)
	// The desktop app opens from Finder with a minimal PATH and names its own decoder.
	// This program starts but cannot decode, unlike one that is missing.
	decoder, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	controlIn, commands := io.Pipe()
	responses, controlOut := io.Pipe()
	t.Cleanup(func() { _ = commands.Close(); _ = responses.Close() })
	command := newAPICommand()
	command.SetArgs([]string{"companion", "--desktop-version", "1.2.3", "--require-protocol", "1", "--origin", origin, "--library", library, "--ffmpeg", decoder, "--state-db", filepath.Join(t.TempDir(), "state.db")})
	command.SetIn(controlIn)
	command.SetOut(controlOut)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = commands.Close(); _ = responses.Close() })
	defer stop()
	done := make(chan error, 1)
	go func() {
		err := command.ExecuteContext(ctx)
		_ = controlOut.CloseWithError(err)
		_ = controlIn.CloseWithError(err)
		done <- err
	}()
	local := json.NewDecoder(responses)
	var ready struct {
		Event     string
		URL       string
		Libraries []api.CompanionLibrary
	}
	if err := local.Decode(&ready); err != nil || ready.Event != "ready" || !strings.HasPrefix(ready.URL, "http://127.0.0.1:") || len(ready.Libraries) != 1 {
		t.Fatal("invalid ready message", ready, err)
	}
	controller := json.NewEncoder(commands)
	client := &http.Client{Timeout: 5 * time.Second}
	call := func(path, method, body, token string, status int, target any) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, ready.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:145.0) Gecko/20100101 Firefox/145.0")
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("%s %s returned %d, want %d", method, path, response.StatusCode, status)
		}
		if target != nil {
			if err := json.NewDecoder(response.Body).Decode(target); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctl := func(request companionControlRequest, result any) {
		t.Helper()
		if err := controller.Encode(request); err != nil {
			t.Fatal(err)
		}
		if err := local.Decode(result); err != nil {
			t.Fatal(err)
		}
	}
	call("/v1/libraries", http.MethodGet, "", "", http.StatusUnauthorized, nil)
	var errorResult map[string]string
	ctl(companionControlRequest{Action: "approve", LibraryKey: "unregistered"}, &errorResult)
	if errorResult["error"] != "approval_unavailable" {
		t.Fatal("unregistered library was approved", errorResult)
	}
	ctl(companionControlRequest{Action: "anything"}, &errorResult)
	if errorResult["error"] != "unknown_action" {
		t.Fatal("unknown action was accepted", errorResult)
	}
	var code map[string]string
	var metadata map[string]any
	call("/v1/companion/version", http.MethodGet, "", "", http.StatusOK, &metadata)
	if metadata["desktop_version"] != "1.2.3" || metadata["protocol"] != float64(api.CompanionProtocol) {
		t.Fatalf("unexpected companion metadata: %v", metadata)
	}
	ctl(companionControlRequest{Action: "approve", LibraryKey: ready.Libraries[0].Key}, &code)
	var paired map[string]any
	call("/v1/companion/pair", http.MethodPost, `{"code":"`+code["code"]+`"}`, "", http.StatusOK, &paired)
	token, _ := paired["token"].(string)
	call("/v1/libraries", http.MethodGet, "", token, http.StatusOK, nil)
	var failure struct{ Error struct{ Code string } }
	call("/v1/libraries/"+ready.Libraries[0].Key+"/tracks/1/pcm", http.MethodPost, `{"sample_rate":48000}`, token, http.StatusUnprocessableEntity, &failure)
	if failure.Error.Code != "pcm_decode_failed" {
		t.Fatal("playback did not use the named decoder", failure)
	}
	var active struct{ Sessions []companionControlSession }
	ctl(companionControlRequest{Action: "sessions"}, &active)
	if len(active.Sessions) != 1 || active.Sessions[0].LibraryKey != ready.Libraries[0].Key || active.Sessions[0].Browser != "Firefox" {
		t.Fatal("unexpected session listing", active)
	}
	// The fetch permission must survive the control protocol, or the browser silently gets ratings only.
	ctl(companionControlRequest{Action: "approve", LibraryKey: ready.Libraries[0].Key, AllowEdits: true, AllowFetch: true}, &code)
	call("/v1/companion/pair", http.MethodPost, `{"code":"`+code["code"]+`"}`, "", http.StatusOK, &paired)
	var listed struct{ Sessions []companionControlSession }
	ctl(companionControlRequest{Action: "sessions"}, &listed)
	fetching := 0
	for _, session := range listed.Sessions {
		if session.AllowFetch {
			fetching++
		}
	}
	if len(listed.Sessions) != 2 || fetching != 1 {
		t.Fatal("the fetch approval did not reach its session", listed)
	}
	var revoked map[string]bool
	ctl(companionControlRequest{Action: "revoke", SessionID: active.Sessions[0].ID}, &revoked)
	if !revoked["revoked"] {
		t.Fatal("active session could not be revoked")
	}
	call("/v1/libraries", http.MethodGet, "", token, http.StatusUnauthorized, nil)
	if err := commands.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("closing the control pipe did not stop the command")
	}
	if response, err := client.Get(ready.URL + "/v1/libraries"); err == nil {
		response.Body.Close()
		t.Fatal("companion continued serving after its parent disconnected")
	}
}

func TestCompanionProtocolPreflight(t *testing.T) {
	var out bytes.Buffer
	cmd := newAPICommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"companion", "version"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var info struct {
		EngineVersion string `json:"engine_version"`
		Protocol      int
	}
	if err := json.Unmarshal(out.Bytes(), &info); err != nil || info.Protocol != api.CompanionProtocol || info.EngineVersion != version {
		t.Fatal(info, err)
	}
	cmd.SetArgs([]string{"companion", "--require-protocol", "999"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "install the matching Engine CLI") {
		t.Fatal(err)
	}
}

func TestCompanionRefusesAnUnusableDecoder(t *testing.T) {
	library := createTestLibrary(t)
	for _, decoder := range []string{"ffmpeg", library, filepath.Join(library, "absent")} {
		cmd := newAPICommand()
		cmd.SetArgs([]string{"companion", "--origin", "https://music.example.com", "--library", library, "--ffmpeg", decoder})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--ffmpeg") {
			t.Fatalf("%s: %v", decoder, err)
		}
	}
}
