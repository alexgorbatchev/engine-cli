package tags

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/companion"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/google/uuid"
)

// TagPlaylistsFolderTitle is the top-level Engine playlist folder holding tag-managed playlists.
const TagPlaylistsFolderTitle = "Tags"

var defaultPaletteColors = map[string]bool{
	"#FF007F": true,
	"#FF0000": true,
	"#FFA500": true,
	"#FFFF00": true,
	"#00FF00": true,
	"#25FDE9": true,
	"#0000FF": true,
	"#660099": true,
}

// TagPlaylistQuery describes the tag, color and rating criteria that keep an Engine playlist current.
type TagPlaylistQuery struct {
	TagsAny   []string `json:"tags_any,omitempty"`
	TagsAll   []string `json:"tags_all,omitempty"`
	TagsNone  []string `json:"tags_none,omitempty"`
	Untagged  bool     `json:"untagged,omitempty"`
	Colors    []string `json:"colors,omitempty"`
	RatingMin *int     `json:"rating_min,omitempty"`
	RatingMax *int     `json:"rating_max,omitempty"`
	Missing   []string `json:"missing,omitempty"`
}

// TagPlaylist links one saved query definition to an ordinary Engine playlist under Tags.
type TagPlaylist struct {
	ID         string           `json:"id"`
	PlaylistID int64            `json:"playlist_id"`
	Name       string           `json:"name"`
	Query      TagPlaylistQuery `json:"query"`
	TrackCount int              `json:"track_count"`
}

// TagPlaylistList is the library's tag playlist definitions alongside the current tags revision.
type TagPlaylistList struct {
	Revision  string        `json:"revision"`
	Playlists []TagPlaylist `json:"playlists"`
}

// CreateTagPlaylistOptions creates or previews a tag-managed Engine playlist.
type CreateTagPlaylistOptions struct {
	Name     string           `json:"name"`
	Query    TagPlaylistQuery `json:"query"`
	Revision string           `json:"revision,omitempty"`
	DryRun   bool             `json:"dry_run"`
}

// CreateTagPlaylistResult reports the resolved name, match count and created Engine playlist.
type CreateTagPlaylistResult struct {
	ID            string           `json:"id,omitempty"`
	PlaylistID    int64            `json:"playlist_id,omitempty"`
	FolderID      int64            `json:"folder_id,omitempty"`
	Name          string           `json:"name"`
	UniqueName    bool             `json:"unique_name"`
	Query         TagPlaylistQuery `json:"query"`
	MatchedTracks int              `json:"matched_tracks"`
	Revision      string           `json:"revision"`
	Applied       bool             `json:"applied"`
}

// DeleteTagPlaylistOptions removes a tag playlist definition and, by default, its Engine playlist.
type DeleteTagPlaylistOptions struct {
	ID           string `json:"id"`
	KeepPlaylist bool   `json:"keep_playlist,omitempty"`
}

// DeleteTagPlaylistResult confirms removal of a tag playlist definition.
type DeleteTagPlaylistResult struct {
	ID         string `json:"id"`
	PlaylistID int64  `json:"playlist_id"`
}

// ReconcileTagPlaylistsOptions reconciles one tag playlist by ID, or every tag playlist when empty.
type ReconcileTagPlaylistsOptions struct {
	ID string `json:"id,omitempty"`
}

// ReconciledTagPlaylist reports membership changes applied to one Engine playlist.
type ReconciledTagPlaylist struct {
	ID         string `json:"id"`
	PlaylistID int64  `json:"playlist_id"`
	Name       string `json:"name"`
	Added      int    `json:"added"`
	Removed    int    `json:"removed"`
	TrackCount int    `json:"track_count"`
	Missing    bool   `json:"missing,omitempty"`
}

// ReconcileTagPlaylistsResult reports every reconciled tag playlist and how many changed.
type ReconcileTagPlaylistsResult struct {
	Playlists []ReconciledTagPlaylist `json:"playlists"`
	Updated   int                     `json:"updated"`
}

func uniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeColorCriterion(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	switch strings.ToLower(v) {
	case "none":
		return "none", nil
	case "other":
		return "other", nil
	}
	normalized, err := colors.Normalize(v)
	if err != nil || normalized == "" {
		return "", failure("tag_playlist_query_invalid", "color criteria must be a #RRGGBB hex color, none, or other")
	}
	return normalized, nil
}

// ValidateQuery normalizes and validates a tag playlist query.
func ValidateQuery(q TagPlaylistQuery, s State, requireKnownValues bool) (TagPlaylistQuery, error) {
	clean := TagPlaylistQuery{
		TagsAny:  uniqueStrings(q.TagsAny),
		TagsAll:  uniqueStrings(q.TagsAll),
		TagsNone: uniqueStrings(q.TagsNone),
		Untagged: q.Untagged,
	}
	if requireKnownValues {
		known := map[string]bool{}
		for _, c := range s.Categories {
			for _, v := range c.Values {
				known[v.ID] = true
			}
		}
		for _, list := range [][]string{clean.TagsAny, clean.TagsAll, clean.TagsNone} {
			for _, id := range list {
				if !known[id] {
					return TagPlaylistQuery{}, failure("tag_not_found", "a tag value in this playlist query no longer exists")
				}
			}
		}
	}
	if len(q.Colors) > 0 {
		seen := map[string]bool{}
		for _, raw := range q.Colors {
			c, err := normalizeColorCriterion(raw)
			if err != nil {
				return TagPlaylistQuery{}, err
			}
			if !seen[c] {
				seen[c] = true
				clean.Colors = append(clean.Colors, c)
			}
		}
	}
	if q.RatingMin != nil {
		if *q.RatingMin < 0 || *q.RatingMin > 5 {
			return TagPlaylistQuery{}, failure("tag_playlist_query_invalid", "rating_min must be between 0 and 5")
		}
		v := *q.RatingMin
		clean.RatingMin = &v
	}
	if q.RatingMax != nil {
		if *q.RatingMax < 0 || *q.RatingMax > 5 {
			return TagPlaylistQuery{}, failure("tag_playlist_query_invalid", "rating_max must be between 0 and 5")
		}
		v := *q.RatingMax
		clean.RatingMax = &v
	}
	if clean.RatingMin != nil && clean.RatingMax != nil && *clean.RatingMin > *clean.RatingMax {
		return TagPlaylistQuery{}, failure("tag_playlist_query_invalid", "rating_min cannot exceed rating_max")
	}
	for _, field := range uniqueStrings(q.Missing) {
		lower := strings.ToLower(field)
		if lower != "rating" && lower != "color" && lower != "tags" {
			return TagPlaylistQuery{}, failure("tag_playlist_query_invalid", "missing criteria support rating, color, and tags")
		}
		if !slices.Contains(clean.Missing, lower) {
			clean.Missing = append(clean.Missing, lower)
		}
	}
	if len(clean.TagsAny) == 0 && len(clean.TagsAll) == 0 && len(clean.TagsNone) == 0 && !clean.Untagged &&
		len(clean.Colors) == 0 && clean.RatingMin == nil && clean.RatingMax == nil && len(clean.Missing) == 0 {
		return TagPlaylistQuery{}, failure("tag_playlist_query_empty", "choose at least one tag, color, or rating filter for a tag playlist")
	}
	return clean, nil
}

func readTagPlaylistsTx(ctx context.Context, tx *sql.Tx) ([]TagPlaylist, error) {
	var version int
	if err := tx.QueryRowContext(ctx, "SELECT version FROM Metadata WHERE id=1").Scan(&version); err != nil {
		return nil, fmt.Errorf("reading custom-tag schema: %w", err)
	}
	if version < 3 {
		return []TagPlaylist{}, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,playlistId,name,queryJson FROM TagPlaylist ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []TagPlaylist{}
	for rows.Next() {
		var p TagPlaylist
		var raw string
		if err := rows.Scan(&p.ID, &p.PlaylistID, &p.Name, &raw); err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Name) == "" || p.PlaylistID <= 0 {
			return nil, failure("tag_store_unavailable", "tag playlist storage contains an invalid row")
		}
		if err := json.Unmarshal([]byte(raw), &p.Query); err != nil {
			return nil, failure("tag_store_unavailable", "tag playlist storage contains an unreadable query")
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func readTagPlaylists(ctx context.Context, library string) (list []TagPlaylist, err error) {
	defer func() { err = storageError(err) }()
	path, err := companion.Database(library, companion.TagsName)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return []TagPlaylist{}, ctx.Err()
	}
	d, err := db.Open(path, true)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return readTagPlaylistsTx(ctx, tx)
}

// ManagedPlaylistIDs maps Engine playlist IDs kept by tag queries to their tag playlist ID.
func ManagedPlaylistIDs(ctx context.Context, library string) (map[int64]string, error) {
	list, err := readTagPlaylists(ctx, library)
	if err != nil {
		return nil, err
	}
	managed := make(map[int64]string, len(list))
	for _, p := range list {
		managed[p.PlaylistID] = p.ID
	}
	return managed, nil
}

// ListPlaylists returns all saved tag playlist definitions with live track counts.
func ListPlaylists(ctx context.Context, engineDB *sql.DB, library string) (*TagPlaylistList, error) {
	s, err := Read(ctx, library)
	if err != nil {
		return nil, err
	}
	list, err := readTagPlaylists(ctx, library)
	if err != nil {
		return nil, err
	}
	for i := range list {
		tracks, err := db.GetPlaylistTracks(ctx, engineDB, list[i].PlaylistID)
		if err == nil {
			list[i].TrackCount = len(tracks)
		}
	}
	return &TagPlaylistList{Revision: revision(s), Playlists: list}, nil
}

// EvaluateQuery returns the Engine track IDs matching q in deterministic ID order.
func EvaluateQuery(ctx context.Context, engineDB *sql.DB, s State, colorState colors.State, q TagPlaylistQuery) ([]int64, error) {
	tagsByOrigin := map[companion.Origin]map[string]bool{}
	for _, a := range s.Assignments {
		origin := companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}
		if tagsByOrigin[origin] == nil {
			tagsByOrigin[origin] = map[string]bool{}
		}
		tagsByOrigin[origin][a.ValueID] = true
	}
	colorByOrigin := map[companion.Origin]string{}
	for _, a := range colorState.Assignments {
		colorByOrigin[companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}] = a.Color
	}
	rows, err := engineDB.QueryContext(ctx, "SELECT id, originDatabaseUuid, originTrackId, COALESCE(rating, 0) FROM Track ORDER BY id ASC")
	if err != nil {
		return nil, fmt.Errorf("reading tracks for tag playlist query: %w", err)
	}
	defer rows.Close()
	matched := []int64{}
	for rows.Next() {
		var id int64
		var originUUID sql.NullString
		var originTrackID sql.NullInt64
		var rating int
		if err := rows.Scan(&id, &originUUID, &originTrackID, &rating); err != nil {
			return nil, err
		}
		origin := companion.Origin{UUID: originUUID.String, ID: originTrackID.Int64}
		held := tagsByOrigin[origin]
		color := colorByOrigin[origin]
		stars := max(0, min(5, rating/20))
		if matchesTrack(q, held, color, stars) {
			matched = append(matched, id)
		}
	}
	return matched, rows.Err()
}

func matchesTrack(q TagPlaylistQuery, held map[string]bool, color string, stars int) bool {
	if len(q.TagsAny) > 0 || q.Untagged {
		anyOK := q.Untagged && len(held) == 0
		if !anyOK {
			for _, id := range q.TagsAny {
				if held[id] {
					anyOK = true
					break
				}
			}
		}
		if !anyOK {
			return false
		}
	}
	for _, id := range q.TagsAll {
		if !held[id] {
			return false
		}
	}
	for _, id := range q.TagsNone {
		if held[id] {
			return false
		}
	}
	if len(q.Colors) > 0 {
		colorOK := false
		for _, want := range q.Colors {
			switch want {
			case "none":
				if color == "" {
					colorOK = true
				}
			case "other":
				if color != "" && !defaultPaletteColors[color] {
					colorOK = true
				}
			default:
				if color == want {
					colorOK = true
				}
			}
			if colorOK {
				break
			}
		}
		if !colorOK {
			return false
		}
	}
	if q.RatingMin != nil && stars < *q.RatingMin {
		return false
	}
	if q.RatingMax != nil && stars > *q.RatingMax {
		return false
	}
	if len(q.Missing) > 0 {
		missingOK := false
		for _, field := range q.Missing {
			switch field {
			case "rating":
				if stars == 0 {
					missingOK = true
				}
			case "color":
				if color == "" {
					missingOK = true
				}
			case "tags":
				if len(held) == 0 {
					missingOK = true
				}
			}
			if missingOK {
				break
			}
		}
		if !missingOK {
			return false
		}
	}
	return true
}

func findTagsFolder(ctx context.Context, engineDB *sql.DB) (int64, bool, error) {
	var id int64
	err := engineDB.QueryRowContext(ctx, "SELECT id FROM Playlist WHERE parentListId = 0 AND lower(title) = lower(?) ORDER BY id ASC LIMIT 1", TagPlaylistsFolderTitle).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("finding Tags folder: %w", err)
	}
	return id, true, nil
}

func resolveUniqueChildName(ctx context.Context, engineDB *sql.DB, parentID int64, base string) (string, bool, error) {
	if parentID == 0 {
		return base, false, nil
	}
	rows, err := engineDB.QueryContext(ctx, "SELECT title FROM Playlist WHERE parentListId = ?", parentID)
	if err != nil {
		return "", false, fmt.Errorf("listing sibling playlists: %w", err)
	}
	defer rows.Close()
	taken := map[string]bool{}
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			return "", false, err
		}
		taken[strings.ToLower(strings.TrimSpace(title))] = true
	}
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	if !taken[strings.ToLower(base)] {
		return base, false, nil
	}
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s (%d)", base, n)
		if !taken[strings.ToLower(candidate)] {
			return candidate, true, nil
		}
	}
}

func mutateTagPlaylists(ctx context.Context, library string, run func(*sql.Tx) error) (err error) {
	defer func() { err = storageError(err) }()
	d, created, err := companion.OpenWrite(ctx, library, companion.TagsName)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		err = errors.Join(err, d.Close())
		if created && !committed {
			err = errors.Join(err, companion.Remove(companion.TagsPath(library)))
		}
	}()
	conn, err := d.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if created {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
	} else if err := upgrade(ctx, tx); err != nil {
		return err
	}
	if err := run(tx); err != nil {
		return err
	}
	err = tx.Commit()
	committed = err == nil
	return err
}

// CheckCreatePlaylist validates tag playlist creation before the collection pipeline starts it.
func CheckCreatePlaylist(ctx context.Context, library string, options CreateTagPlaylistOptions) error {
	if _, _, err := normalizedName(options.Name); err != nil {
		return err
	}
	s, err := Read(ctx, library)
	if err != nil {
		return err
	}
	if options.Revision != "" {
		if err := checkRevision(options.Revision, s); err != nil {
			return err
		}
	}
	_, err = ValidateQuery(options.Query, s, true)
	return err
}

// CreatePlaylist previews or creates an ordinary Engine playlist under Tags backed by a saved tag query.
func CreatePlaylist(ctx context.Context, engineDB *sql.DB, library string, options CreateTagPlaylistOptions) (*CreateTagPlaylistResult, error) {
	name, _, err := normalizedName(options.Name)
	if err != nil {
		return nil, err
	}
	s, err := Read(ctx, library)
	if err != nil {
		return nil, err
	}
	if options.Revision != "" {
		if err := checkRevision(options.Revision, s); err != nil {
			return nil, err
		}
	}
	query, err := ValidateQuery(options.Query, s, true)
	if err != nil {
		return nil, err
	}
	colorState, err := colors.Read(ctx, library)
	if err != nil {
		return nil, err
	}
	matched, err := EvaluateQuery(ctx, engineDB, s, colorState, query)
	if err != nil {
		return nil, err
	}
	folderID, hasFolder, err := findTagsFolder(ctx, engineDB)
	if err != nil {
		return nil, err
	}
	finalName, uniqueName, err := resolveUniqueChildName(ctx, engineDB, folderID, name)
	if err != nil {
		return nil, err
	}
	result := &CreateTagPlaylistResult{
		FolderID:      folderID,
		Name:          finalName,
		UniqueName:    uniqueName,
		Query:         query,
		MatchedTracks: len(matched),
		Revision:      revision(s),
		Applied:       false,
	}
	if options.DryRun {
		return result, nil
	}
	if !hasFolder {
		folderID, err = db.CreatePlaylist(ctx, engineDB, TagPlaylistsFolderTitle, 0, true)
		if err != nil {
			return nil, err
		}
		result.FolderID = folderID
	}
	playlistID, err := db.CreatePlaylist(ctx, engineDB, finalName, folderID, false)
	if err != nil {
		return nil, err
	}
	for _, trackID := range matched {
		if _, err := db.AddTrackToPlaylist(ctx, engineDB, playlistID, trackID); err != nil {
			return nil, err
		}
	}
	defID := uuid.NewString()
	rawQuery, err := json.Marshal(query)
	if err != nil {
		return nil, err
	}
	if err := mutateTagPlaylists(ctx, library, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO TagPlaylist(id,playlistId,name,queryJson) VALUES(?,?,?,?)", defID, playlistID, finalName, string(rawQuery))
		return err
	}); err != nil {
		return nil, err
	}
	result.ID = defID
	result.PlaylistID = playlistID
	result.Applied = true
	return result, nil
}

// CheckDeletePlaylist validates deleting a tag playlist before the collection pipeline starts it.
func CheckDeletePlaylist(ctx context.Context, library string, options DeleteTagPlaylistOptions) error {
	list, err := readTagPlaylists(ctx, library)
	if err != nil {
		return err
	}
	for _, p := range list {
		if p.ID == options.ID {
			return nil
		}
	}
	return failure("tag_playlist_not_found", "the tag playlist no longer exists")
}

// DeletePlaylist removes a tag playlist definition and, unless KeepPlaylist is set, its Engine playlist.
func DeletePlaylist(ctx context.Context, engineDB *sql.DB, library string, options DeleteTagPlaylistOptions) (*DeleteTagPlaylistResult, error) {
	list, err := readTagPlaylists(ctx, library)
	if err != nil {
		return nil, err
	}
	var target *TagPlaylist
	for i := range list {
		if list[i].ID == options.ID {
			target = &list[i]
			break
		}
	}
	if target == nil {
		return nil, failure("tag_playlist_not_found", "the tag playlist no longer exists")
	}
	if !options.KeepPlaylist {
		var exists bool
		if err := engineDB.QueryRowContext(ctx, "SELECT 1 FROM Playlist WHERE id = ?", target.PlaylistID).Scan(&exists); err == nil {
			if err := db.DeletePlaylist(ctx, engineDB, target.PlaylistID, false); err != nil {
				return nil, err
			}
		} else if err != sql.ErrNoRows {
			return nil, err
		}
	}
	if err := mutateTagPlaylists(ctx, library, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM TagPlaylist WHERE id = ?", target.ID)
		return err
	}); err != nil {
		return nil, err
	}
	return &DeleteTagPlaylistResult{ID: target.ID, PlaylistID: target.PlaylistID}, nil
}

// PruneDeletedPlaylists removes tag playlist definitions whose Engine playlist was removed.
func PruneDeletedPlaylists(ctx context.Context, engineDB *sql.DB, library string) error {
	list, err := readTagPlaylists(ctx, library)
	if err != nil || len(list) == 0 {
		return err
	}
	missing := []string{}
	for _, p := range list {
		var exists bool
		err := engineDB.QueryRowContext(ctx, "SELECT 1 FROM Playlist WHERE id = ?", p.PlaylistID).Scan(&exists)
		if err == sql.ErrNoRows {
			missing = append(missing, p.ID)
		} else if err != nil {
			return err
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return mutateTagPlaylists(ctx, library, func(tx *sql.Tx) error {
		for _, id := range missing {
			if _, err := tx.ExecContext(ctx, "DELETE FROM TagPlaylist WHERE id = ?", id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReconcilePlaylists brings tag-managed Engine playlists in m.db up to date with current tags, colors, and ratings.
func ReconcilePlaylists(ctx context.Context, engineDB *sql.DB, library, onlyID string) (*ReconcileTagPlaylistsResult, error) {
	list, err := readTagPlaylists(ctx, library)
	if err != nil {
		return nil, err
	}
	result := &ReconcileTagPlaylistsResult{Playlists: []ReconciledTagPlaylist{}}
	if len(list) == 0 {
		if onlyID != "" {
			return nil, failure("tag_playlist_not_found", "the tag playlist no longer exists")
		}
		return result, nil
	}
	if onlyID != "" {
		filtered := []TagPlaylist{}
		for _, p := range list {
			if p.ID == onlyID {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			return nil, failure("tag_playlist_not_found", "the tag playlist no longer exists")
		}
		list = filtered
	}
	s, err := Read(ctx, library)
	if err != nil {
		return nil, err
	}
	colorState, err := colors.Read(ctx, library)
	if err != nil {
		return nil, err
	}
	for _, def := range list {
		var title string
		err := engineDB.QueryRowContext(ctx, "SELECT title FROM Playlist WHERE id = ?", def.PlaylistID).Scan(&title)
		if err == sql.ErrNoRows {
			if onlyID != "" {
				return nil, failure("tag_playlist_not_found", "the Engine playlist backing this tag playlist no longer exists")
			}
			result.Playlists = append(result.Playlists, ReconciledTagPlaylist{
				ID: def.ID, PlaylistID: def.PlaylistID, Name: def.Name, Missing: true,
			})
			continue
		}
		if err != nil {
			return nil, err
		}
		desired, err := EvaluateQuery(ctx, engineDB, s, colorState, def.Query)
		if err != nil {
			return nil, err
		}
		currentTracks, err := db.GetPlaylistTracks(ctx, engineDB, def.PlaylistID)
		if err != nil {
			return nil, err
		}
		desiredSet := make(map[int64]bool, len(desired))
		for _, id := range desired {
			desiredSet[id] = true
		}
		currentSet := make(map[int64]bool, len(currentTracks))
		removed := 0
		for _, tr := range currentTracks {
			currentSet[tr.ID] = true
			if !desiredSet[tr.ID] {
				if err := db.RemoveTrackFromPlaylist(ctx, engineDB, def.PlaylistID, tr.ID); err != nil {
					return nil, err
				}
				removed++
			}
		}
		added := 0
		for _, id := range desired {
			if !currentSet[id] {
				if _, err := db.AddTrackToPlaylist(ctx, engineDB, def.PlaylistID, id); err != nil {
					return nil, err
				}
				added++
			}
		}
		if added > 0 || removed > 0 {
			result.Updated++
		}
		result.Playlists = append(result.Playlists, ReconciledTagPlaylist{
			ID:         def.ID,
			PlaylistID: def.PlaylistID,
			Name:       title,
			Added:      added,
			Removed:    removed,
			TrackCount: len(desired),
		})
	}
	return result, nil
}
