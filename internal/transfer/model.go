// Package transfer synchronizes explicitly selected Engine library entities.
package transfer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	libraryidentity "github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/importsource"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
	"github.com/alexgorbatchev/engine-cli/internal/tags"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

type Scope struct {
	Root         bool     `json:"root"`
	PlaylistIDs  []int64  `json:"playlist_ids"`
	PlaylistRefs []string `json:"playlist_refs"`
}
type PlaylistMapping struct {
	SourceID      int64 `json:"source_id"`
	DestinationID int64 `json:"destination_id"`
}
type Options struct {
	Source          string            `json:"source"`
	Destination     string            `json:"destination"`
	Scope           Scope             `json:"scope"`
	PlaylistMap     []PlaylistMapping `json:"playlist_map"`
	DryRun          bool              `json:"dry_run"`
	Mirror          bool              `json:"mirror"`
	Conflict        string            `json:"conflict"`
	ConflictChoices map[string]string `json:"conflict_choices,omitempty"`
	Exclude         []string          `json:"exclude,omitempty"`
	Media           string            `json:"media"`
	PlanToken       string            `json:"plan_token"`
	NoBackup        bool              `json:"-"`
	// CheckMutation supplies the CLI or HTTP process observation at the mutation
	// boundary. Applying without it is refused: Desktop cannot be confirmed closed.
	CheckMutation func(context.Context) error `json:"-"`
}
type Summary struct {
	BytesRequiredEstimate            int64  `json:"bytes_required_estimate"`
	BytesAvailable                   uint64 `json:"bytes_available"`
	TracksAdded                      int    `json:"tracks_added"`
	TracksReused                     int    `json:"tracks_reused"`
	TracksUpdated                    int    `json:"tracks_updated"`
	TracksRemoved                    int    `json:"tracks_removed"`
	PlaylistsAdded                   int    `json:"playlists_added"`
	PlaylistsUpdated                 int    `json:"playlists_updated"`
	PlaylistsRemoved                 int    `json:"playlists_removed"`
	SmartlistsAdded                  int    `json:"smartlists_added"`
	SmartlistsUpdated                int    `json:"smartlists_updated"`
	SmartlistsRemoved                int    `json:"smartlists_removed"`
	SourceSmartlistsReconnected      int    `json:"source_smartlists_reconnected"`
	SourceSmartlistsOmitted          int    `json:"source_smartlists_omitted"`
	DestinationSmartlistsReconnected int    `json:"destination_smartlists_reconnected"`
	DestinationSmartlistsRemoved     int    `json:"destination_smartlists_removed"`
	FilesCopied                      int    `json:"files_copied"`
	BytesToCopy                      int64  `json:"bytes_to_copy"`
	BytesToPreserve                  int64  `json:"bytes_to_preserve"`
	Conflicts                        int    `json:"conflicts"`
}
type Change struct {
	Entity           string      `json:"entity"`
	ID               string      `json:"id"`
	Action           string      `json:"action"`
	SourceID         int64       `json:"source_id,omitempty"`
	DestinationID    int64       `json:"destination_id,omitempty"`
	Label            string      `json:"label,omitempty"`
	Artist           string      `json:"artist,omitempty"`
	Bytes            int64       `json:"bytes,omitempty"`
	PlaylistIDs      []int64     `json:"playlist_ids,omitempty"`
	DestinationTitle string      `json:"destination_title,omitempty"`
	Field            string      `json:"field,omitempty"`
	SourceValue      string      `json:"source_value,omitempty"`
	DestinationValue string      `json:"destination_value,omitempty"`
	Diffs            []FieldDiff `json:"diffs,omitempty"`
	// Code is a stable identifier for Reason, so clients can explain a change without parsing its text.
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
}
type Report struct {
	Applicable    bool                   `json:"applicable"`
	PlanToken     string                 `json:"plan_token"`
	OperationID   string                 `json:"operation_id,omitempty"`
	Summary       Summary                `json:"summary"`
	Changes       []Change               `json:"changes"`
	Conflicts     []Change               `json:"conflicts"`
	Warnings      []string               `json:"warnings"`
	AudioMatches  []AudioMatch           `json:"audio_matches"`
	PlaylistSizes map[int64]PlaylistSize `json:"playlist_sizes,omitempty"`
	UndoCoverage  undocoverage.Coverage  `json:"undo_coverage"`
}
type row map[string]any
type entity struct {
	Kind        string
	Key         string
	ID          int64
	Values      row
	Performance row
	Art         row
	Members     []string
	Parent      string
	Next        string
	File        string
	Hash        string
	Size        int64
}
type baseline struct {
	Source      string
	Destination string
}
type state struct {
	Version   int
	Library   string
	Playlists map[string]string
	Peers     map[string]map[string]baseline
	Revisions map[string]uint64
	Tracks    map[string]string
}

// Registration replaces the Engine UUID a library synced under with its
// instance ID, so state recorded before registration still belongs to it.
func (st state) peer(c *collection) map[string]baseline {
	if b, ok := st.Peers[c.Instance]; ok {
		return b
	}
	return st.Peers[c.UUID]
}
func (st state) revision(c *collection) uint64 {
	if r, ok := st.Revisions[c.Instance]; ok {
		return r
	}
	return st.Revisions[c.UUID]
}

type collection struct {
	Path            string
	UUID            string
	Instance        string
	Registry        *libraryidentity.Registry
	Entities        map[string]*entity
	Playlists       map[int64]string
	State           state
	Schema          map[string][]string
	SmartlistSchema string
	Tags            tags.State
	Imports         importsource.State
	Colors          colors.State
	Smartlists      *history.SmartlistProjection
}
type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func digest(v any) string {
	b, _ := json.Marshal(v)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
func number(v any) int64                    { n, _ := v.(int64); return n }
func str(v any) string                      { s, _ := v.(string); return s }
func quoted(s string) string                { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func identity(uuid string, id int64) string { return uuid + ":" + strconv.FormatInt(id, 10) }
func statePath(path string) string          { return filepath.Join(path, ".engine-cli", "sync", "state.json") }
func loadState(path, uuid string) (state, error) {
	s := state{Version: 1, Library: uuid, Playlists: map[string]string{}, Peers: map[string]map[string]baseline{}, Revisions: map[string]uint64{}, Tracks: map[string]string{}}
	b, err := os.ReadFile(statePath(path))
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	if s.Version != 1 || s.Library != uuid || s.Playlists == nil || s.Peers == nil || s.Revisions == nil {
		return s, fmt.Errorf("sync state does not belong to this library or is damaged")
	}
	if s.Tracks == nil {
		s.Tracks = map[string]string{}
	}
	return s, nil
}
func openLibrary(path string, write bool) (*sql.DB, error) {
	p := filepath.Join(path, "Database2", "m.db")
	if info, err := os.Stat(p); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("library database is not a regular file")
	}
	mode := "ro"
	if write {
		mode = "rw"
	}
	uriPath := filepath.ToSlash(p)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	query := url.Values{"mode": {mode}, "_pragma": {"busy_timeout(5000)"}}
	if write {
		query.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: uriPath, RawQuery: query.Encode()}
	database, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	if write {
		// Close each native connection after its owner releases it, including
		// when a failed commit could not complete its rollback.
		database.SetMaxIdleConns(0)
	}
	return database, nil
}
func rows(ctx context.Context, q queryer, table string) ([]row, []string, error) {
	r, err := q.QueryContext(ctx, "SELECT * FROM "+quoted(table))
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	cols, err := r.Columns()
	if err != nil {
		return nil, nil, err
	}
	result := []row{}
	for r.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err = r.Scan(ptrs...); err != nil {
			return nil, nil, err
		}
		v := row{}
		for i, c := range cols {
			v[c] = values[i]
		}
		result = append(result, v)
	}
	return result, cols, r.Err()
}
func clone(v row) row {
	r := row{}
	for k, x := range v {
		r[k] = x
	}
	return r
}
func without(v row, keys ...string) row {
	r := clone(v)
	for _, k := range keys {
		delete(r, k)
	}
	return r
}
func orderedKeys(m map[string]*entity) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func fileHash(ctx context.Context, path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("media is not a regular file: %s", path)
	}
	h := sha256.New()
	total, err := stream(ctx, h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}
func stream(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	const chunk = 128 * 1024
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := io.CopyN(dst, src, chunk)
		total += n
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}
func mediaPath(base, path string) string {
	return filepath.Clean(mediapath.Resolve(base, path))
}
