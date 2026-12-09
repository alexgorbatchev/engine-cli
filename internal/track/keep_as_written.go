package track

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/sidecar"
)

const maxKeepAsWrittenEntries = 2048
const maxKeepAsWrittenBytes = 512

type keepAsWrittenFile struct {
	Version   int      `json:"version"`
	Spellings []string `json:"spellings"`
}

func keepAsWrittenPath(libDir string) string {
	return filepath.Join(libDir, ".engine-cli", "keep-as-written.json")
}

// normalizeSpellings validates, trims, deduplicates (case-insensitively), and sorts spellings.
func normalizeSpellings(items []string) ([]string, error) {
	if len(items) > maxKeepAsWrittenEntries {
		return nil, fmt.Errorf("keep at most %d spellings", maxKeepAsWrittenEntries)
	}
	seen := make(map[string]string, len(items))
	order := make([]string, 0, len(items))
	for _, raw := range items {
		value := strings.TrimSpace(raw)
		if value == "" {
			return nil, fmt.Errorf("keep-as-written spellings must not be empty")
		}
		if !utf8.ValidString(value) || len(value) > maxKeepAsWrittenBytes {
			return nil, fmt.Errorf("keep-as-written spelling must be valid UTF-8 of at most %d bytes", maxKeepAsWrittenBytes)
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; !ok {
			order = append(order, key)
		}
		seen[key] = value
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, seen[key])
	}
	slices.SortFunc(out, func(a, b string) int {
		if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return out, nil
}

// ReadKeepAsWritten returns the library's saved keep-as-written spelling list.
// A missing file is treated as an empty list without creating storage.
func ReadKeepAsWritten(ctx context.Context, libDir string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if libDir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(keepAsWrittenPath(libDir))
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading keep-as-written list: %w", err)
	}
	var doc keepAsWrittenFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parsing keep-as-written list: %w", err)
	}
	return normalizeSpellings(doc.Spellings)
}

func computeKeepAsWrittenDelta(saved, add, remove []string) (next, effectiveAdd, effectiveRemove []string, draftSet map[string]bool, err error) {
	normSaved, err := normalizeSpellings(saved)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	normAdd, err := normalizeSpellings(add)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	normRemove, err := normalizeSpellings(remove)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	savedMap := make(map[string]string, len(normSaved))
	for _, s := range normSaved {
		savedMap[strings.ToLower(s)] = s
	}
	removeMap := make(map[string]bool, len(normRemove))
	for _, s := range normRemove {
		key := strings.ToLower(s)
		if existing, ok := savedMap[key]; ok {
			removeMap[key] = true
			effectiveRemove = append(effectiveRemove, existing)
		}
	}
	resultMap := make(map[string]string, len(normSaved)+len(normAdd))
	for k, v := range savedMap {
		if !removeMap[k] {
			resultMap[k] = v
		}
	}
	draftSet = make(map[string]bool)
	for _, s := range normAdd {
		key := strings.ToLower(s)
		if existing, ok := resultMap[key]; ok && existing == s {
			continue
		}
		resultMap[key] = s
		effectiveAdd = append(effectiveAdd, s)
		draftSet[key] = true
	}
	all := make([]string, 0, len(resultMap))
	for _, v := range resultMap {
		all = append(all, v)
	}
	next, err = normalizeSpellings(all)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return next, effectiveAdd, effectiveRemove, draftSet, nil
}

func preserveKeepAsWritten(ctx context.Context, libDir string) error {
	if libDir == "" {
		return nil
	}
	return history.Preserve(ctx, keepAsWrittenPath(libDir))
}

func writeKeepAsWritten(ctx context.Context, libDir string, spellings []string) error {
	if libDir == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path := keepAsWrittenPath(libDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	doc := keepAsWrittenFile{Version: 1, Spellings: spellings}
	if doc.Spellings == nil {
		doc.Spellings = []string{}
	}
	return sidecar.WriteJSON(ctx, path, doc)
}
