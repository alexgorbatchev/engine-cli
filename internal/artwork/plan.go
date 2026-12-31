package artwork

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

const (
	NormalizePlanStaleCode = "artwork_normalize_plan_stale"
	PrunePlanStaleCode     = "prune_plan_stale"
)

// NormalizeOptions configures reviewed artwork normalization.
type NormalizeOptions struct {
	Exclude   []string `json:"exclude"`
	DryRun    bool     `json:"dry_run"`
	PlanToken string   `json:"plan_token"`
}

// NormalizePlanItem describes one non-square cover in a reviewed normalize plan.
type NormalizePlanItem struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	ArtID         int64  `json:"art_id,omitempty"`
	TrackID       int64  `json:"track_id,omitempty"`
	Title         string `json:"title,omitempty"`
	Artist        string `json:"artist,omitempty"`
	Label         string `json:"label"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	SizeBytes     int64  `json:"size_bytes"`
	BeforePreview string `json:"before_preview,omitempty"`
	AfterPreview  string `json:"after_preview,omitempty"`
	Excluded      bool   `json:"excluded"`
}

// NormalizePlan is the dry-run preview for track.artwork.normalize.
type NormalizePlan struct {
	TotalTracks    int                   `json:"total_tracks"`
	NonSquareCount int                   `json:"non_square_count"`
	IncludedCount  int                   `json:"included_count"`
	ExcludedCount  int                   `json:"excluded_count"`
	AlreadySquare  int                   `json:"already_square"`
	Items          []NormalizePlanItem   `json:"items"`
	PlanToken      string                `json:"plan_token"`
	UndoCoverage   undocoverage.Coverage `json:"undo_coverage"`
}

// NormalizePlanResult extends NormalizeReport with review metadata.
type NormalizePlanResult struct {
	NormalizeReport
	Unchanged bool `json:"unchanged,omitempty"`
}

// PruneOptions configures reviewed artwork pruning.
type PruneOptions struct {
	Exclude   []string `json:"exclude"`
	DryRun    bool     `json:"dry_run"`
	PlanToken string   `json:"plan_token"`
}

// Prune item kinds. The leftover kinds are rows of tracks that no longer exist.
const (
	PruneKindCover       = "db_row"
	PruneKindCacheFile   = "cache_file"
	PruneKindPerformance = "performance_data"
	PruneKindPrepare     = "prepare_entry"
)

// PrunePlanItem describes one unused database row or cached artwork file.
type PrunePlanItem struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	ArtID     int64  `json:"art_id,omitempty"`
	TrackID   int64  `json:"track_id,omitempty"`
	Filename  string `json:"filename,omitempty"`
	Label     string `json:"label"`
	Hash      string `json:"hash,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	Preview   string `json:"preview,omitempty"`
	Excluded  bool   `json:"excluded"`
}

// PrunePlan is the dry-run preview for library.prune.
type PrunePlan struct {
	TotalCount    int                   `json:"total_count"`
	IncludedCount int                   `json:"included_count"`
	ExcludedCount int                   `json:"excluded_count"`
	TotalBytes    int64                 `json:"total_bytes"`
	IncludedBytes int64                 `json:"included_bytes"`
	Items         []PrunePlanItem       `json:"items"`
	PlanToken     string                `json:"plan_token"`
	UndoCoverage  undocoverage.Coverage `json:"undo_coverage"`
}

// PrunePlanResult extends PruneReport with byte totals and unchanged status.
type PrunePlanResult struct {
	PruneReport
	DeletedBytes int64 `json:"deletedBytes"`
	Unchanged    bool  `json:"unchanged,omitempty"`
}

// PlanNormalize inspects stored AlbumArt rows and cached artwork files without modifying anything.
func PlanNormalize(ctx context.Context, database *sql.DB, artCacheDir string, opts NormalizeOptions) (*NormalizePlan, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	tracks, err := db.GetAllTracks(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("fetching tracks: %w", err)
	}
	artRows, err := db.GetAllAlbumArt(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("fetching album art: %w", err)
	}
	trackByArtID := make(map[int64]db.Track)
	for _, t := range tracks {
		if t.AlbumArtID.Valid && t.AlbumArtID.Int64 > 0 {
			if _, ok := trackByArtID[t.AlbumArtID.Int64]; !ok {
				trackByArtID[t.AlbumArtID.Int64] = t
			}
		}
	}

	excluded := make(map[string]bool, len(opts.Exclude))
	for _, id := range opts.Exclude {
		excluded[strings.TrimSpace(id)] = true
	}

	items := make([]NormalizePlanItem, 0)
	alreadySquare := 0

	for i, row := range artRows {
		progress.Item(progress.Range(ctx, 10, 75), "artwork.normalize.plan", i+1, len(artRows))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(row.AlbumArt) == 0 {
			continue
		}
		cfg, _, decErr := image.DecodeConfig(bytes.NewReader(row.AlbumArt))
		if decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			continue
		}
		if cfg.Width == cfg.Height {
			alreadySquare++
			continue
		}
		id := fmt.Sprintf("art:%d", row.ID)
		label := fmt.Sprintf("Cover %d", row.ID)
		var trackID int64
		var title, artist string
		if t, ok := trackByArtID[row.ID]; ok {
			trackID = t.ID
			title = t.Title.String
			artist = t.Artist.String
			if title != "" {
				label = title
			}
		}
		beforePrev, afterPrev := renderSquarePreviews(row.AlbumArt)
		items = append(items, NormalizePlanItem{
			ID:            id,
			Kind:          "album_art",
			ArtID:         row.ID,
			TrackID:       trackID,
			Title:         title,
			Artist:        artist,
			Label:         label,
			Width:         cfg.Width,
			Height:        cfg.Height,
			SizeBytes:     int64(len(row.AlbumArt)),
			BeforePreview: beforePrev,
			AfterPreview:  afterPrev,
			Excluded:      excluded[id],
		})
	}

	if artCacheDir != "" && existsDir(artCacheDir) {
		entries, _ := os.ReadDir(artCacheDir)
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
				continue
			}
			data, readErr := os.ReadFile(filepath.Join(artCacheDir, e.Name()))
			if readErr != nil || len(data) == 0 {
				continue
			}
			cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data))
			if decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width == cfg.Height {
				continue
			}
			id := "cache:" + e.Name()
			beforePrev, afterPrev := renderSquarePreviews(data)
			items = append(items, NormalizePlanItem{
				ID:            id,
				Kind:          "cache",
				Label:         e.Name(),
				Width:         cfg.Width,
				Height:        cfg.Height,
				SizeBytes:     int64(len(data)),
				BeforePreview: beforePrev,
				AfterPreview:  afterPrev,
				Excluded:      excluded[id],
			})
		}
	}

	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	includedCount := 0
	excludedCount := 0
	for _, it := range items {
		if it.Excluded {
			excludedCount++
		} else {
			includedCount++
		}
	}
	plan := &NormalizePlan{
		TotalTracks:    len(tracks),
		NonSquareCount: len(items),
		IncludedCount:  includedCount,
		ExcludedCount:  excludedCount,
		AlreadySquare:  alreadySquare,
		Items:          items,
	}
	plan.UndoCoverage = normalizeUndoCoverage(items)
	token, err := hashNormalizePlan(plan)
	if err != nil {
		return nil, err
	}
	plan.PlanToken = token
	return plan, nil
}

// ApplyNormalize verifies the plan token and crops each included non-square cover to 1:1 square.
func ApplyNormalize(ctx context.Context, database *sql.DB, artCacheDir string, opts NormalizeOptions) (*NormalizePlanResult, error) {
	plan, err := PlanNormalize(ctx, database, artCacheDir, opts)
	if err != nil {
		return nil, err
	}
	if opts.PlanToken != "" && plan.PlanToken != opts.PlanToken {
		return nil, &progress.Error{
			Code:  NormalizePlanStaleCode,
			Cause: fmt.Errorf("artwork changed since normalization was reviewed"),
		}
	}

	if artCacheDir != "" {
		_ = os.MkdirAll(artCacheDir, 0o755)
	}
	artRows, err := db.GetAllAlbumArt(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("fetching album art: %w", err)
	}
	byID := make(map[int64]db.AlbumArtRecord, len(artRows))
	for _, r := range artRows {
		byID[r.ID] = r
	}

	result := &NormalizePlanResult{
		NormalizeReport: NormalizeReport{
			TotalTracks:   plan.TotalTracks,
			AlreadySquare: plan.AlreadySquare,
		},
	}

	for i, item := range plan.Items {
		progress.Item(progress.Range(ctx, 10, 95), "artwork.normalize.apply", i+1, len(plan.Items))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if item.Excluded {
			continue
		}
		switch item.Kind {
		case "album_art":
			row, ok := byID[item.ArtID]
			if !ok {
				return nil, &progress.Error{Code: NormalizePlanStaleCode, Cause: fmt.Errorf("album art %d no longer exists", item.ArtID)}
			}
			sqBytes, cropErr := cropToSquareJPEG(row.AlbumArt)
			if cropErr != nil {
				result.ErrorCount++
				continue
			}
			sum := sha1.Sum(sqBytes)
			newHash := hex.EncodeToString(sum[:])
			hashBase64URL := base64.RawURLEncoding.EncodeToString(sum[:])
			if err := db.UpdateAlbumArtByID(ctx, database, row.ID, newHash, sqBytes); err != nil {
				return nil, err
			}
			if artCacheDir != "" {
				if err := writeCache(ctx, sqBytes,
					filepath.Join(artCacheDir, hashBase64URL+".jpg"),
					filepath.Join(artCacheDir, newHash+".jpg"),
				); err != nil {
					return nil, err
				}
			}
			result.NormalizedCount++
		case "cache":
			filePath := filepath.Join(artCacheDir, item.Label)
			raw, readErr := os.ReadFile(filePath)
			if readErr != nil {
				result.ErrorCount++
				continue
			}
			sqBytes, cropErr := cropToSquareJPEG(raw)
			if cropErr != nil {
				result.ErrorCount++
				continue
			}
			if err := writeCache(ctx, sqBytes, filePath); err != nil {
				return nil, err
			}
			result.NormalizedCount++
		}
	}
	result.Unchanged = result.NormalizedCount == 0
	return result, nil
}

// PlanPrune lists every unreferenced AlbumArt DB row and orphaned cache image with sizes and previews,
// and every performance data or prepare list row of a track that no longer exists.
func PlanPrune(ctx context.Context, database *sql.DB, artCacheDir string, opts PruneOptions) (*PrunePlan, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	tracks, err := db.GetAllTracks(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("fetching tracks: %w", err)
	}
	referencedArtIDs := make(map[int64]bool)
	referencedHashes := make(map[string]bool)
	for _, t := range tracks {
		if t.AlbumArtID.Valid && t.AlbumArtID.Int64 > 0 {
			referencedArtIDs[t.AlbumArtID.Int64] = true
		}
		if t.AlbumArtSourceHash.Valid && t.AlbumArtSourceHash.String != "" {
			h := strings.ToLower(t.AlbumArtSourceHash.String)
			referencedHashes[h] = true
			if b, errHex := hex.DecodeString(h); errHex == nil {
				referencedHashes[strings.ToLower(base64.RawURLEncoding.EncodeToString(b))] = true
			}
		}
	}

	allArt, err := db.GetAllAlbumArt(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("fetching album art: %w", err)
	}

	excluded := make(map[string]bool, len(opts.Exclude))
	for _, id := range opts.Exclude {
		excluded[strings.TrimSpace(id)] = true
	}

	items := make([]PrunePlanItem, 0)
	for _, art := range allArt {
		if referencedArtIDs[art.ID] {
			if art.Hash != "" {
				h := strings.ToLower(art.Hash)
				referencedHashes[h] = true
				if b, errHex := hex.DecodeString(h); errHex == nil {
					referencedHashes[strings.ToLower(base64.RawURLEncoding.EncodeToString(b))] = true
				}
			}
			continue
		}
		id := fmt.Sprintf("art:%d", art.ID)
		label := "Unused database cover"
		if art.Hash != "" {
			shortHash := art.Hash
			if len(shortHash) > 8 {
				shortHash = shortHash[:8]
			}
			label = "Unused cover (" + shortHash + ")"
		}
		items = append(items, PrunePlanItem{
			ID:        id,
			Kind:      "db_row",
			ArtID:     art.ID,
			Label:     label,
			Hash:      art.Hash,
			SizeBytes: int64(len(art.AlbumArt)),
			Preview:   renderThumbnail(art.AlbumArt),
			Excluded:  excluded[id],
		})
	}

	if artCacheDir != "" && existsDir(artCacheDir) {
		entries, errDir := os.ReadDir(artCacheDir)
		if errDir == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				baseName := strings.TrimSuffix(name, filepath.Ext(name))
				if referencedHashes[strings.ToLower(baseName)] {
					continue
				}
				filePath := filepath.Join(artCacheDir, name)
				var size int64
				var preview string
				if info, infoErr := e.Info(); infoErr == nil {
					size = info.Size()
				}
				if data, readErr := os.ReadFile(filePath); readErr == nil && len(data) > 0 {
					preview = renderThumbnail(data)
				}
				id := "file:" + name
				items = append(items, PrunePlanItem{
					ID:        id,
					Kind:      "cache_file",
					Filename:  name,
					Label:     name,
					SizeBytes: size,
					Preview:   preview,
					Excluded:  excluded[id],
				})
			}
		}
	}

	leftovers, err := db.LeftoverTrackRows(ctx, database)
	if err != nil {
		return nil, err
	}
	for _, row := range leftovers {
		item := leftoverItem(row)
		item.Excluded = excluded[item.ID]
		items = append(items, item)
	}

	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	plan := &PrunePlan{
		TotalCount: len(items),
		Items:      items,
	}
	for _, it := range items {
		plan.TotalBytes += it.SizeBytes
		if it.Excluded {
			plan.ExcludedCount++
		} else {
			plan.IncludedCount++
			plan.IncludedBytes += it.SizeBytes
		}
	}
	plan.UndoCoverage = pruneUndoCoverage(items)
	token, err := hashPrunePlan(plan)
	if err != nil {
		return nil, err
	}
	plan.PlanToken = token
	return plan, nil
}

// ApplyPrune verifies the reviewed plan token and removes only non-excluded items, preserving files for undo.
func ApplyPrune(ctx context.Context, database *sql.DB, artCacheDir string, opts PruneOptions) (*PrunePlanResult, error) {
	plan, err := PlanPrune(ctx, database, artCacheDir, opts)
	if err != nil {
		return nil, err
	}
	if opts.PlanToken != "" && plan.PlanToken != opts.PlanToken {
		return nil, &progress.Error{
			Code:  PrunePlanStaleCode,
			Cause: fmt.Errorf("unused artwork changed since prune was reviewed"),
		}
	}
	result := &PrunePlanResult{}
	for i, item := range plan.Items {
		progress.Item(progress.Range(ctx, 10, 95), "artwork.prune.apply", i+1, len(plan.Items))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if item.Excluded {
			continue
		}
		switch item.Kind {
		case "db_row":
			if err := db.DeleteAlbumArt(ctx, database, item.ArtID); err != nil {
				return nil, err
			}
			result.DeletedDBRows++
			result.DeletedBytes += item.SizeBytes
		case "cache_file":
			filePath := filepath.Join(artCacheDir, item.Filename)
			if err := history.Preserve(ctx, filePath); err != nil {
				return nil, err
			}
			if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			result.DeletedDiskFiles++
			result.DeletedBytes += item.SizeBytes
		case PruneKindPerformance, PruneKindPrepare:
			if err := db.DeleteLeftoverTrackRow(ctx, database, leftoverRow(item)); err != nil {
				return nil, err
			}
			result.count(item.Kind)
			result.DeletedBytes += item.SizeBytes
		}
	}
	result.Unchanged = result.PruneReport == PruneReport{}
	return result, nil
}

func leftoverItem(row db.LeftoverTrackRow) PrunePlanItem {
	item := PrunePlanItem{TrackID: row.TrackID, SizeBytes: row.Bytes}
	if row.Table == db.PerformanceDataTable {
		item.Kind, item.ID = PruneKindPerformance, fmt.Sprintf("performance:%d", row.ID)
		item.Label = fmt.Sprintf("Performance data of removed track %d", row.TrackID)
		return item
	}
	item.Kind, item.ID = PruneKindPrepare, fmt.Sprintf("prepare:%d", row.ID)
	item.Label = fmt.Sprintf("Prepare list entry of removed track %d", row.TrackID)
	return item
}

// leftoverRow is the row a leftover item names; its ID follows the item's prefix.
func leftoverRow(item PrunePlanItem) db.LeftoverTrackRow {
	row := db.LeftoverTrackRow{Table: db.PreparelistTable, TrackID: item.TrackID}
	if item.Kind == PruneKindPerformance {
		row.Table = db.PerformanceDataTable
	}
	_, number, _ := strings.Cut(item.ID, ":")
	row.ID, _ = strconv.ParseInt(number, 10, 64)
	return row
}

func (r *PruneReport) count(kind string) {
	if kind == PruneKindPerformance {
		r.DeletedPerformanceRows++
		return
	}
	r.DeletedPrepareRows++
}

func cropToSquareJPEG(data []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	side := w
	if h < side {
		side = h
	}
	x0 := b.Min.X + (w-side)/2
	y0 := b.Min.Y + (h-side)/2
	dst := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(dst, dst.Bounds(), img, image.Pt(x0, y0), draw.Src)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func renderThumbnail(data []byte) string {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	scaled := scaleNearest(img, 64)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, scaled, &jpeg.Options{Quality: 75}); err != nil {
		return ""
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(out.Bytes())
}

func renderSquarePreviews(data []byte) (string, string) {
	before := renderThumbnail(data)
	sq, err := cropToSquareJPEG(data)
	if err != nil {
		return before, ""
	}
	return before, renderThumbnail(sq)
}

func scaleNearest(src image.Image, maxDim int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	dw, dh := sw, sh
	if sw >= sh && sw > maxDim {
		dw = maxDim
		dh = max(1, (sh*maxDim)/sw)
	} else if sh > sw && sh > maxDim {
		dh = maxDim
		dw = max(1, (sw*maxDim)/sh)
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		sy := b.Min.Y + (y*sh)/dh
		for x := range dw {
			sx := b.Min.X + (x*sw)/dw
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

func hashNormalizePlan(plan *NormalizePlan) (string, error) {
	type itemKey struct {
		ID       string `json:"id"`
		Width    int    `json:"width"`
		Height   int    `json:"height"`
		Size     int64  `json:"size"`
		Excluded bool   `json:"excluded"`
	}
	keys := make([]itemKey, 0, len(plan.Items))
	for _, it := range plan.Items {
		keys = append(keys, itemKey{ID: it.ID, Width: it.Width, Height: it.Height, Size: it.SizeBytes, Excluded: it.Excluded})
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func hashPrunePlan(plan *PrunePlan) (string, error) {
	type itemKey struct {
		ID       string `json:"id"`
		Hash     string `json:"hash"`
		Size     int64  `json:"size"`
		Excluded bool   `json:"excluded"`
	}
	keys := make([]itemKey, 0, len(plan.Items))
	for _, it := range plan.Items {
		keys = append(keys, itemKey{ID: it.ID, Hash: it.Hash, Size: it.SizeBytes, Excluded: it.Excluded})
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// normalizeUndoCoverage states what one Undo of a reviewed normalize does: covers
// stored in the collection come back from its snapshot, and history keeps the
// original bytes of every cached image it squares.
func normalizeUndoCoverage(items []NormalizePlanItem) undocoverage.Coverage {
	stored, cached := 0, 0
	for _, it := range items {
		switch {
		case it.Excluded:
		case it.Kind == "cache":
			cached++
		default:
			stored++
		}
	}
	return undocoverage.Of(undocoverage.RestoresValues(stored, undocoverage.UnitCover), undocoverage.RestoresFileContents(cached))
}

// pruneUndoCoverage states what one Undo of a reviewed prune does: removed image and
// leftover track rows come back from the collection snapshot, and history keeps every deleted cache file.
func pruneUndoCoverage(items []PrunePlanItem) undocoverage.Coverage {
	images, leftovers, files := 0, 0, 0
	for _, it := range items {
		switch {
		case it.Excluded:
		case it.Kind == PruneKindCacheFile:
			files++
		case it.Kind == PruneKindCover:
			images++
		default:
			leftovers++
		}
	}
	return undocoverage.Of(undocoverage.RestoresRemoved(images, undocoverage.UnitImage),
		undocoverage.RestoresRemoved(leftovers, undocoverage.UnitRow), undocoverage.RestoresDeletedFiles(files))
}
