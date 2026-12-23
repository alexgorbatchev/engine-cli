package fileidentity

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// FoldName is equal for names that a filesystem which ignores letter case or
// Unicode composition stores as one.
func FoldName(name string) string { return strings.ToLower(norm.NFC.String(name)) }

// SameEntry compares names whose existing files already have equal native
// identities. It verifies differing spellings against the filesystem so
// distinct hard links on a case-sensitive directory remain distinct.
func SameEntry(first, second string) bool {
	if first == second {
		return true
	}
	firstBase, secondBase := filepath.Base(first), filepath.Base(second)
	folded := FoldName(firstBase)
	if folded != FoldName(secondBase) {
		return false
	}
	firstDir, secondDir := filepath.Dir(first), filepath.Dir(second)
	if firstDir != secondDir {
		a, errA := os.Stat(firstDir)
		b, errB := os.Stat(secondDir)
		if errA != nil || errB != nil || !os.SameFile(a, b) {
			return false
		}
	}
	if firstBase == secondBase {
		return true
	}
	entries, err := os.ReadDir(secondDir)
	if err != nil {
		return false
	}
	spellings := 0
	for _, entry := range entries {
		if FoldName(entry.Name()) == folded {
			spellings++
		}
	}
	return spellings == 1
}
