package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
)

// Tree node kinds. Smartlists have no Playlist row and are identified by listUuid.
const (
	TreeNodePlaylist  = "playlist"
	TreeNodeSmartlist = "smartlist"
)

// TreeNode is one ordinary playlist or saved Smartlist in native sibling order.
// Playlist nodes carry ID and TrackCount; folders (playlists with children) also carry
// SubtreeTrackCount for the deduplicated tracks across their descendant playlists.
// Smartlist nodes carry UUID and are leaves.
type TreeNode struct {
	Kind              string
	ID                int64
	UUID              string
	Title             string
	ParentID          int64
	TrackCount        int
	SubtreeTrackCount *int
	// ReadOnly marks a Smartlist whose rule document Engine DJ Desktop does not edit.
	ReadOnly bool
	Children []TreeNode
}

// TreeIssue identifies a saved Smartlist that cannot be placed in the tree.
type TreeIssue struct {
	UUID  string
	Title string
	Code  string
}

// PlaylistTree is the mixed playlist and Smartlist hierarchy read from one snapshot.
type PlaylistTree struct {
	Nodes  []TreeNode
	Issues []TreeIssue
}

type smartlistTreeRow struct {
	savedSmartlist
	readOnly bool
}

// ReadPlaylistTree reads ordinary playlists, saved Smartlists and membership counts
// in one read-only transaction. Smartlists with damaged links are reported as
// issues instead of being placed, so the rest of the tree stays usable.
func ReadPlaylistTree(ctx context.Context, database *sql.DB) (*PlaylistTree, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	tx, err := database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	playlists, err := playlistRows(ctx, tx)
	if err != nil {
		return nil, err
	}
	paths, err := playlistPaths(playlists)
	if err != nil {
		return nil, err
	}
	counts, memberships, err := playlistTrackMemberships(ctx, tx)
	if err != nil {
		return nil, err
	}
	exists, err := hasSmartlistTable(ctx, tx)
	if err != nil {
		return nil, err
	}
	var saved []smartlistTreeRow
	if exists {
		if saved, err = smartlistTreeRows(ctx, tx); err != nil {
			return nil, err
		}
	}
	links := make([]savedSmartlist, len(saved))
	for i, row := range saved {
		links[i] = row.savedSmartlist
	}
	issues, _, err := inspectSmartlistLinks(ctx, playlists, paths, links)
	if err != nil {
		return nil, err
	}
	return buildPlaylistTree(playlists, paths, counts, memberships, saved, issues)
}

type trackOriginKey struct {
	trackID int64
	dbUUID  string
}

func playlistTrackMemberships(ctx context.Context, tx *sql.Tx) (map[int64]int, map[int64]map[trackOriginKey]struct{}, error) {
	rows, err := tx.QueryContext(ctx, `SELECT listId, trackId, COALESCE(databaseUuid, '') FROM PlaylistEntity`)
	if err != nil {
		return nil, nil, fmt.Errorf("counting playlist tracks: %w", err)
	}
	defer rows.Close()
	counts := make(map[int64]int)
	memberships := make(map[int64]map[trackOriginKey]struct{})
	for rows.Next() {
		var listID, trackID int64
		var dbUUID string
		if err := rows.Scan(&listID, &trackID, &dbUUID); err != nil {
			return nil, nil, err
		}
		counts[listID]++
		if memberships[listID] == nil {
			memberships[listID] = make(map[trackOriginKey]struct{})
		}
		memberships[listID][trackOriginKey{trackID: trackID, dbUUID: dbUUID}] = struct{}{}
	}
	return counts, memberships, rows.Err()
}

func smartlistTreeRows(ctx context.Context, tx *sql.Tx) ([]smartlistTreeRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT listUuid,COALESCE(title,''),COALESCE(parentPlaylistPath,''),COALESCE(nextPlaylistPath,''),COALESCE(nextListUuid,''),COALESCE(rules,'') FROM Smartlist ORDER BY listUuid`)
	if err != nil {
		return nil, fmt.Errorf("querying Smartlists: %w", err)
	}
	defer rows.Close()
	var result []smartlistTreeRow
	identities := make(map[string]bool)
	for rows.Next() {
		var row smartlistTreeRow
		var rules string
		if err := rows.Scan(&row.id, &row.name, &row.parent, &row.next, &row.nextID, &rules); err != nil {
			return nil, err
		}
		if identities[row.id] {
			return nil, fmt.Errorf("Smartlist contains duplicate identities")
		}
		identities[row.id] = true
		row.readOnly = !smartlistRulesEditable(rules)
		result = append(result, row)
	}
	return result, rows.Err()
}

// smartlistRulesEditable reports whether Desktop edits a rule document: its
// parser (0x10145c59c) marks every document read-only unless rv is the integer
// 1 or 2. Rules of a later version are skipped on read, not a read-only marker.
// Text that is not a JSON document is treated as read-only.
func smartlistRulesEditable(rules string) bool {
	var document struct {
		RV json.RawMessage `json:"rv"`
	}
	if err := json.Unmarshal([]byte(rules), &document); err != nil {
		return false
	}
	// Only the JSON integers 1 and 2: strings, fractions and exponents are not.
	version := string(document.RV)
	return version == "1" || version == "2"
}

func buildPlaylistTree(playlists []playlistRow, paths map[int64]string, counts map[int64]int, memberships map[int64]map[trackOriginKey]struct{}, saved []smartlistTreeRow, detected []SmartlistIssue) (*PlaylistTree, error) {
	tree := &PlaylistTree{Nodes: []TreeNode{}, Issues: []TreeIssue{}}
	flagged := make(map[string]string, len(detected))
	for _, issue := range detected {
		if _, seen := flagged[issue.UUID]; !seen {
			flagged[issue.UUID] = issue.Kind
		}
	}
	pathIDs := make(map[string][]int64, len(paths))
	for id, path := range paths {
		pathIDs[path] = append(pathIDs[path], id)
	}
	byUUID := make(map[string]smartlistTreeRow, len(saved))
	// Chains keyed by parent playlist, then by the ordinary sibling they precede (0 ends the folder).
	predecessor := make(map[string]string)
	tails := make(map[int64]map[int64]string)
	for _, row := range saved {
		byUUID[row.id] = row
		if _, isFlagged := flagged[row.id]; isFlagged {
			continue
		}
		if row.nextID != "" {
			predecessor[row.nextID] = row.id
			continue
		}
		// The detector flags every row whose paths do not name exactly one playlist; an
		// unresolved row left here is never placed rather than placed at a guess.
		parents, nexts := pathIDs[row.parent], pathIDs[row.next]
		if len(parents) != 1 || (row.next != "" && len(nexts) != 1) {
			continue
		}
		parent := parents[0]
		var next int64
		if row.next != "" {
			next = nexts[0]
		}
		if tails[parent] == nil {
			tails[parent] = make(map[int64]string)
		}
		tails[parent][next] = row.id
	}
	placed := make(map[string]bool, len(saved))
	// chain walks predecessors back from a tail; a flagged or missing link breaks the whole chain.
	chain := func(tail string) []string {
		ids := []string{tail}
		for current := tail; ; {
			previous, ok := predecessor[current]
			if !ok {
				break
			}
			if slices.Contains(ids, previous) {
				return nil
			}
			ids = append(ids, previous)
			current = previous
		}
		slices.Reverse(ids)
		return ids
	}
	smartlistNodes := func(parent, next int64) []TreeNode {
		tail, ok := tails[parent][next]
		if !ok {
			return nil
		}
		var nodes []TreeNode
		for _, id := range chain(tail) {
			row := byUUID[id]
			placed[id] = true
			nodes = append(nodes, TreeNode{Kind: TreeNodeSmartlist, UUID: row.id, Title: row.name, ParentID: parent, ReadOnly: row.readOnly})
		}
		return nodes
	}
	byID := make(map[int64]playlistRow, len(playlists))
	for _, p := range playlists {
		byID[p.ID] = p
	}
	var build func(parent int64) ([]TreeNode, map[trackOriginKey]struct{}, error)
	build = func(parent int64) ([]TreeNode, map[trackOriginKey]struct{}, error) {
		order, err := siblingOrder(playlists, parent)
		if err != nil {
			return nil, nil, err
		}
		nodes := []TreeNode{}
		combined := make(map[trackOriginKey]struct{})
		for _, id := range order {
			nodes = append(nodes, smartlistNodes(parent, id)...)
			children, childTracks, err := build(id)
			if err != nil {
				return nil, nil, err
			}
			nodeTracks := make(map[trackOriginKey]struct{}, len(memberships[id])+len(childTracks))
			for key := range memberships[id] {
				nodeTracks[key] = struct{}{}
				combined[key] = struct{}{}
			}
			for key := range childTracks {
				nodeTracks[key] = struct{}{}
				combined[key] = struct{}{}
			}
			p := byID[id]
			var subtreeCount *int
			if len(children) > 0 {
				total := len(nodeTracks)
				subtreeCount = &total
			}
			nodes = append(nodes, TreeNode{
				Kind:              TreeNodePlaylist,
				ID:                p.ID,
				Title:             p.Title,
				ParentID:          p.ParentListID,
				TrackCount:        counts[p.ID],
				SubtreeTrackCount: subtreeCount,
				Children:          children,
			})
		}
		return append(nodes, smartlistNodes(parent, 0)...), combined, nil
	}
	nodes, _, err := build(0)
	if err != nil {
		return nil, err
	}
	tree.Nodes = nodes
	for _, row := range saved {
		if placed[row.id] {
			continue
		}
		code, isFlagged := flagged[row.id]
		if !isFlagged {
			// Every link of an unflagged row resolved, so its chain was broken elsewhere.
			code = "sibling_link_invalid"
		}
		tree.Issues = append(tree.Issues, TreeIssue{UUID: row.id, Title: row.name, Code: code})
	}
	return tree, nil
}
