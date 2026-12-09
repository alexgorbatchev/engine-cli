package transfer

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// FieldDiff describes one human-readable difference between source and destination.
type FieldDiff struct {
	Field       string `json:"field"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

// PlaylistSize reports how many tracks and audio bytes belong to one source playlist subtree.
type PlaylistSize struct {
	Tracks int   `json:"tracks"`
	Bytes  int64 `json:"bytes"`
}

func trackLabel(e *entity) string {
	if e == nil {
		return ""
	}
	if title := strings.TrimSpace(str(e.Values["title"])); title != "" {
		return title
	}
	if e.File != "" {
		return filepath.Base(e.File)
	}
	return ""
}

func trackArtist(e *entity) string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(str(e.Values["artist"]))
}

var trackDiffFields = []struct {
	column string
	label  string
}{
	{"title", "title"},
	{"artist", "artist"},
	{"album", "album"},
	{"genre", "genre"},
	{"comment", "comment"},
	{"label", "label"},
	{"composer", "composer"},
	{"remixer", "remixer"},
	{"year", "year"},
	{"bpm", "bpm"},
	{"rating", "rating"},
	{"key", "key"},
}

func formatTrackField(column string, v any) string {
	if v == nil {
		return ""
	}
	switch column {
	case "rating":
		n := number(v)
		if n <= 0 {
			return "Unrated"
		}
		stars := (n + 10) / 20
		if stars == 1 {
			return "1 star"
		}
		return fmt.Sprintf("%d stars", stars)
	case "bpm", "year", "key":
		if n, ok := v.(int64); ok {
			if n == 0 && column != "key" {
				return ""
			}
			return strconv.FormatInt(n, 10)
		}
		if f, ok := v.(float64); ok {
			if f == 0 {
				return ""
			}
			return strconv.FormatFloat(f, 'f', -1, 64)
		}
	}
	return strings.TrimSpace(str(v))
}

func diffTrack(src, dst *entity) []FieldDiff {
	if src == nil || dst == nil {
		return nil
	}
	var diffs []FieldDiff
	for _, field := range trackDiffFields {
		sv := formatTrackField(field.column, src.Values[field.column])
		dv := formatTrackField(field.column, dst.Values[field.column])
		if sv != dv {
			diffs = append(diffs, FieldDiff{Field: field.label, Source: sv, Destination: dv})
		}
	}
	if src.Hash != "" && dst.Hash != "" && src.Hash != dst.Hash {
		diffs = append(diffs, FieldDiff{
			Field:       "audio",
			Source:      filepath.Base(src.File),
			Destination: filepath.Base(dst.File),
		})
	}
	if !reflect.DeepEqual(src.Performance, dst.Performance) {
		diffs = append(diffs, FieldDiff{
			Field:       "cues_grid",
			Source:      "Source cues and grid",
			Destination: "Destination cues and grid",
		})
	}
	if !reflect.DeepEqual(src.Art, dst.Art) {
		diffs = append(diffs, FieldDiff{
			Field:       "artwork",
			Source:      artworkLabel(src.Art),
			Destination: artworkLabel(dst.Art),
		})
	}
	return diffs
}

func artworkLabel(art row) string {
	if art == nil {
		return "None"
	}
	return "Artwork"
}

func diffPlaylist(src, dst *entity) []FieldDiff {
	if src == nil || dst == nil {
		return nil
	}
	var diffs []FieldDiff
	st := strings.TrimSpace(str(src.Values["title"]))
	dt := strings.TrimSpace(str(dst.Values["title"]))
	if st != dt {
		diffs = append(diffs, FieldDiff{Field: "title", Source: st, Destination: dt})
	}
	if !slices.Equal(src.Members, dst.Members) {
		diffs = append(diffs, FieldDiff{
			Field:       "tracks",
			Source:      fmt.Sprintf("%d tracks", len(src.Members)),
			Destination: fmt.Sprintf("%d tracks", len(dst.Members)),
		})
	}
	if src.Parent != dst.Parent {
		diffs = append(diffs, FieldDiff{
			Field:       "parent",
			Source:      "Moved",
			Destination: "Current folder",
		})
	}
	return diffs
}

func formatTagAssignment(c *collection, e *entity) string {
	if c == nil || e == nil {
		return "None"
	}
	ids := tagValues(e)
	if len(ids) == 0 {
		return "None"
	}
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		val := c.Entities["tag_value:"+id]
		if val == nil {
			labels = append(labels, id)
			continue
		}
		name := str(val.Values["name"])
		cat := c.Entities["tag_category:"+str(val.Values["category"])]
		if cat != nil && str(cat.Values["name"]) != "" {
			labels = append(labels, str(cat.Values["name"])+": "+name)
		} else {
			labels = append(labels, name)
		}
	}
	sort.Strings(labels)
	return strings.Join(labels, ", ")
}

func formatColorValue(e *entity) string {
	if e == nil {
		return "None"
	}
	if color := strings.TrimSpace(str(e.Values["color"])); color != "" {
		return color
	}
	return "None"
}

func trackPlaylistMembership(c *collection) map[string][]int64 {
	membership := map[string][]int64{}
	for _, key := range orderedKeys(c.Entities) {
		e := c.Entities[key]
		if e.Kind != "playlist" {
			continue
		}
		for _, member := range e.Members {
			if !slices.Contains(membership[member], e.ID) {
				membership[member] = append(membership[member], e.ID)
			}
		}
	}
	for trackKey := range membership {
		slices.Sort(membership[trackKey])
	}
	return membership
}

func computePlaylistSizes(c *collection) map[int64]PlaylistSize {
	children := map[string][]string{}
	for _, key := range orderedKeys(c.Entities) {
		e := c.Entities[key]
		if e.Kind == "playlist" && e.Parent != "" {
			children[e.Parent] = append(children[e.Parent], key)
		}
	}
	sizes := map[int64]PlaylistSize{}
	for _, key := range orderedKeys(c.Entities) {
		e := c.Entities[key]
		if e.Kind != "playlist" {
			continue
		}
		seenTracks := map[string]bool{}
		var totalBytes int64
		stack := []string{key}
		seenPlaylists := map[string]bool{key: true}
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			pe := c.Entities[cur]
			if pe == nil {
				continue
			}
			for _, member := range pe.Members {
				if seenTracks[member] {
					continue
				}
				seenTracks[member] = true
				if tr := c.Entities[member]; tr != nil {
					if tr.Size > 0 {
						totalBytes += tr.Size
					} else if fb := number(tr.Values["fileBytes"]); fb > 0 {
						totalBytes += fb
					}
				}
			}
			for _, child := range children[cur] {
				if !seenPlaylists[child] {
					seenPlaylists[child] = true
					stack = append(stack, child)
				}
			}
		}
		sizes[e.ID] = PlaylistSize{Tracks: len(seenTracks), Bytes: totalBytes}
	}
	return sizes
}

func (p *plan) enrichChange(c *Change, src, dst *entity, trackPlaylists map[string][]int64) {
	switch c.Entity {
	case "track":
		ref := src
		if ref == nil {
			ref = dst
		}
		c.Label = trackLabel(ref)
		c.Artist = trackArtist(ref)
		if ref != nil {
			c.Bytes = ref.Size
		}
		if ids := trackPlaylists[c.ID]; len(ids) > 0 {
			c.PlaylistIDs = slices.Clone(ids)
		}
		if src != nil && dst != nil {
			c.Diffs = diffTrack(src, dst)
			if len(c.Diffs) > 0 {
				c.Field = c.Diffs[0].Field
				c.SourceValue = c.Diffs[0].Source
				c.DestinationValue = c.Diffs[0].Destination
			}
		}
	case "playlist":
		if src != nil && dst != nil {
			c.Diffs = diffPlaylist(src, dst)
			if len(c.Diffs) > 0 {
				c.Field = c.Diffs[0].Field
				c.SourceValue = c.Diffs[0].Source
				c.DestinationValue = c.Diffs[0].Destination
			}
		}
	case "tag_assignment":
		trackKey := ""
		if src != nil {
			trackKey = str(src.Values["track"])
		} else if dst != nil {
			trackKey = str(dst.Values["track"])
		}
		tr := p.source.Entities[trackKey]
		if tr == nil {
			tr = p.destination.Entities[trackKey]
		}
		c.Label = trackLabel(tr)
		c.Artist = trackArtist(tr)
		if ids := trackPlaylists[trackKey]; len(ids) > 0 {
			c.PlaylistIDs = slices.Clone(ids)
		}
		c.Field = "tags"
		c.SourceValue = formatTagAssignment(p.source, src)
		c.DestinationValue = formatTagAssignment(p.destination, dst)
		c.Diffs = []FieldDiff{{Field: "tags", Source: c.SourceValue, Destination: c.DestinationValue}}
	case "color_assignment":
		trackKey := ""
		if src != nil {
			trackKey = str(src.Values["track"])
		} else if dst != nil {
			trackKey = str(dst.Values["track"])
		}
		tr := p.source.Entities[trackKey]
		if tr == nil {
			tr = p.destination.Entities[trackKey]
		}
		c.Label = trackLabel(tr)
		c.Artist = trackArtist(tr)
		if ids := trackPlaylists[trackKey]; len(ids) > 0 {
			c.PlaylistIDs = slices.Clone(ids)
		}
		c.Field = "color"
		c.SourceValue = formatColorValue(src)
		c.DestinationValue = formatColorValue(dst)
		c.Diffs = []FieldDiff{{Field: "color", Source: c.SourceValue, Destination: c.DestinationValue}}
	}
}
