package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/api"
	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
	"github.com/alexgorbatchev/engine-cli/internal/state"
	"github.com/spf13/cobra"
)

func newCompanionCommand() *cobra.Command {
	var port int
	var origin, statePath string
	var libraries []string
	command := &cobra.Command{
		Use:   "companion",
		Short: "Serve approved local library access for a desktop companion",
		Long:  "Start a loopback browser API. The desktop companion controls approval and revocation through stdin and stdout.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(libraries) == 0 {
				return errors.New("specify at least one existing library with --library")
			}
			if statePath == "" {
				var err error
				statePath, err = state.DefaultPath()
				if err != nil {
					return err
				}
			}
			config := api.Config{LibraryDir: libraries[0], LibraryPaths: libraries, StatePath: statePath}
			return serveCompanion(cmd.Context(), config, port, origin, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	command.Flags().StringVar(&origin, "origin", "", "Exact HTTPS origin of the hosted app")
	command.Flags().StringArrayVar(&libraries, "library", nil, "Open an existing library; repeat for multiple paths")
	command.Flags().IntVar(&port, "port", 0, "Loopback HTTP port (0 selects an available port)")
	command.Flags().StringVar(&statePath, "state-db", "", "Persistent library preferences database (default: XDG state directory)")
	return command
}

type companionControlRequest struct {
	Action     string `json:"action"`
	LibraryKey string `json:"library_key"`
	AllowEdits bool   `json:"allow_edits"`
	SessionID  string `json:"session_id"`
}

type companionControlSession struct {
	ID         string    `json:"id"`
	LibraryKey string    `json:"library_key"`
	AllowEdits bool      `json:"allow_edits"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func serveCompanion(ctx context.Context, config api.Config, port int, origin string, in io.Reader, out io.Writer) error {
	if port < 0 || port > 65535 {
		return errors.New("port must be between 0 and 65535")
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("starting companion listener: %w", err)
	}
	defer listener.Close()
	app, err := api.NewCompanionServer(config)
	if err != nil {
		return err
	}
	defer app.Close()
	access, err := app.CompanionHandler(listener.Addr().(*net.TCPAddr).AddrPort(), origin)
	if err != nil {
		return err
	}
	defer access.Close()
	server := &http.Server{
		Handler: access, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	defer server.Close()
	encoder := json.NewEncoder(out)
	if err := encoder.Encode(struct {
		Event     string                 `json:"event"`
		URL       string                 `json:"url"`
		Libraries []api.CompanionLibrary `json:"libraries"`
	}{"ready", "http://" + listener.Addr().String(), app.CompanionLibraries()}); err != nil {
		return err
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	controlDone := make(chan error, 1)
	go func() { controlDone <- runCompanionControl(in, encoder, access) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-serveDone:
		return err
	case err := <-controlDone:
		return err
	}
}

func runCompanionControl(in io.Reader, out *json.Encoder, access *api.CompanionAccess) error {
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		var request companionControlRequest
		var result any
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			result = map[string]string{"error": "invalid_request"}
		} else {
			switch request.Action {
			case "approve":
				code, err := access.Approve(browsergrant.Access{LibraryKey: request.LibraryKey, AllowEdits: request.AllowEdits})
				if err != nil {
					result = map[string]string{"error": "approval_unavailable"}
				} else {
					result = map[string]string{"code": code}
				}
			case "sessions":
				active := access.Sessions()
				sessions := make([]companionControlSession, 0, len(active))
				for _, session := range active {
					sessions = append(sessions, companionControlSession{session.ID, session.Access.LibraryKey, session.Access.AllowEdits, session.ExpiresAt})
				}
				result = map[string]any{"sessions": sessions}
			case "revoke":
				result = map[string]bool{"revoked": access.Revoke(request.SessionID)}
			default:
				result = map[string]string{"error": "unknown_action"}
			}
		}
		if err := out.Encode(result); err != nil {
			return err
		}
	}
	return scanner.Err()
}
