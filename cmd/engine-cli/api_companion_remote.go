package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/api"
	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
	"github.com/alexgorbatchev/engine-cli/internal/remoteaccess"
	"github.com/alexgorbatchev/engine-cli/internal/state"
	"github.com/spf13/cobra"
)

func newCompanionRemoteCommand() *cobra.Command {
	var origin, statePath, ffmpeg string
	var libraries []string
	command := &cobra.Command{
		Use:   "remote",
		Short: "Share approved libraries through a remote access service",
		Long:  "Enroll this computer with the account service of a hosted app and answer that account's requests for approved libraries. The desktop companion sends approvals through stdin and reads results from stdout. It connects out and opens no port.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(libraries) == 0 {
				return errors.New("specify at least one existing library with --library")
			}
			if err := checkDecoder(ffmpeg); err != nil {
				return err
			}
			if statePath == "" {
				var err error
				if statePath, err = state.DefaultPath(); err != nil {
					return err
				}
			}
			access, err := remoteaccess.Open(origin, filepath.Dir(statePath))
			if err != nil {
				return errors.New("origin must be the exact HTTPS origin of the hosted app")
			}
			app, err := api.NewCompanionServer(api.Config{LibraryDir: libraries[0], LibraryPaths: libraries, StatePath: statePath, FFmpeg: ffmpeg})
			if err != nil {
				return err
			}
			defer app.Close()
			ctx, cancel := context.WithCancel(cmd.Context())
			served := make(chan struct{})
			go func() {
				defer close(served)
				access.Serve(ctx, func(w http.ResponseWriter, r *http.Request, browser string, library remoteaccess.Library) {
					app.ServeRemoteRequest(w, r, browser, browsergrant.Access{LibraryKey: library.Key, AllowEdits: library.AllowEdits})
				})
			}()
			// The app must stay open until the last remote request has stopped.
			defer func() { cancel(); <-served }()
			return serveCompanionRemote(ctx, access, app.CompanionLibraries(), cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	command.Flags().StringVar(&origin, "origin", "", "Exact HTTPS origin of the hosted app")
	command.Flags().StringArrayVar(&libraries, "library", nil, "Offer an existing library for approval; repeat for multiple paths")
	command.Flags().StringVar(&ffmpeg, "ffmpeg", "", decoderFlagHelp)
	command.Flags().StringVar(&statePath, "state-db", "", "Library preferences database; the credential is kept beside it")
	return command
}

type remoteControlRequest struct {
	Action    string                 `json:"action"`
	Name      string                 `json:"name"`
	AccountID string                 `json:"account_id"`
	Libraries []remoteaccess.Library `json:"libraries"`
}

type remoteLibrary struct {
	Key  string `json:"key"`
	Path string `json:"path"`
	Name string `json:"name"`
}

func serveCompanionRemote(ctx context.Context, access *remoteaccess.Access, opened []api.CompanionLibrary, in io.Reader, out io.Writer) error {
	// Closing stdin also abandons a request that is still waiting for the service.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	offered := make([]remoteLibrary, 0, len(opened))
	for _, library := range opened {
		offered = append(offered, remoteLibrary{library.Key, library.Path, remoteaccess.Label(filepath.Base(library.Path), "Engine Library")})
	}
	host, _ := os.Hostname()
	name := remoteaccess.Label(strings.TrimSuffix(host, ".local"), "Laptop")
	encoder := json.NewEncoder(out)
	if err := encoder.Encode(map[string]any{"event": "ready", "name": name, "libraries": offered}); err != nil {
		return err
	}
	lines := make(chan []byte)
	scanned := make(chan error, 1)
	go func() {
		defer cancel()
		scanner := bufio.NewScanner(in)
		for scanner.Scan() {
			select {
			case lines <- append([]byte(nil), scanner.Bytes()...):
			case <-ctx.Done():
				return
			}
		}
		scanned <- scanner.Err()
	}()
	for {
		select {
		case line := <-lines:
			if err := encoder.Encode(remoteControl(ctx, access, offered, name, line)); err != nil {
				return err
			}
		case <-ctx.Done():
			select {
			case err := <-scanned:
				return err
			default:
				return nil
			}
		}
	}
}

func remoteControl(ctx context.Context, access *remoteaccess.Access, offered []remoteLibrary, name string, line []byte) any {
	var request remoteControlRequest
	if json.Unmarshal(line, &request) != nil {
		return map[string]string{"error": "invalid_request"}
	}
	var result any
	var err error
	switch request.Action {
	case "status":
		result, err = access.Status(ctx)
	case "enroll":
		result, err = access.Enroll(ctx, remoteaccess.Label(request.Name, name))
	case "poll":
		result, err = access.Poll(ctx)
	case "approve", "libraries":
		var approved []remoteaccess.Library
		if approved, err = offeredLibraries(offered, request.Libraries); err != nil {
			break
		}
		if request.Action == "approve" {
			result, err = access.Approve(ctx, request.AccountID, approved)
		} else {
			result, err = access.SetLibraries(ctx, approved)
		}
	case "cancel":
		err = access.Cancel(ctx)
		result = map[string]bool{"cancelled": true}
	case "remove":
		var told bool
		told, err = access.Remove(ctx)
		result = map[string]bool{"removed": true, "service_told": told}
	default:
		return map[string]string{"error": "unknown_action"}
	}
	if err == nil {
		return result
	}
	var failure remoteaccess.Failure
	if errors.As(err, &failure) {
		return map[string]string{"error": string(failure)}
	}
	return map[string]string{"error": "remote_state_unwritable"}
}

const errLibraryNotOffered remoteaccess.Failure = "library_not_offered"

// offeredLibraries names each approval from this process's own open libraries.
func offeredLibraries(offered []remoteLibrary, approved []remoteaccess.Library) ([]remoteaccess.Library, error) {
	result := make([]remoteaccess.Library, 0, len(approved))
	seen := map[string]bool{}
	for _, want := range approved {
		found := false
		for _, library := range offered {
			if library.Key == want.Key && !seen[want.Key] {
				found = true
				seen[want.Key] = true
				result = append(result, remoteaccess.Library{Key: library.Key, Name: library.Name, AllowEdits: want.AllowEdits})
			}
		}
		if !found {
			return nil, errLibraryNotOffered
		}
	}
	return result, nil
}
