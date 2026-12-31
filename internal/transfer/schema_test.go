package transfer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// A library that records no usable schema version is refused by name, not with the database driver's error.
func TestSyncRefusesLibraryWithoutSchemaVersion(t *testing.T) {
	for _, tt := range []struct{ name, change, says string }{
		{"blank version", "UPDATE Information SET schemaVersionMajor=NULL, schemaVersionMinor=NULL, schemaVersionPatch=NULL", "records no database version"},
		{"partial version", "UPDATE Information SET schemaVersionPatch=NULL", "records no database version"},
		{"not a number", "UPDATE Information SET schemaVersionMajor='three'", "records no database version"},
		{"no version columns", "ALTER TABLE Information DROP COLUMN schemaVersionMajor", "records no database version"},
		{"no information row", "DELETE FROM Information", "records no database version"},
		{"older version", "UPDATE Information SET schemaVersionMajor=2", "is database version 2.0.2"},
	} {
		for _, side := range []string{"source", "destination"} {
			t.Run(tt.name+" "+side, func(t *testing.T) {
				source, s := library(t, "source")
				destination, d := library(t, "dest")
				changed, path := d, destination
				if side == "source" {
					changed, path = s, source
				}
				execSQL(t, changed, tt.change)
				_, err := Run(context.Background(), Options{Source: source, Destination: destination, Scope: Scope{Root: true}, DryRun: true})
				var refusal *progress.Error
				if !errors.As(err, &refusal) || refusal.Code != "sync_"+side+"_schema_unsupported" {
					t.Fatalf("error %v", err)
				}
				for _, want := range []string{tt.says, path, "3.0.2"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("%q does not say %q", err, want)
					}
				}
			})
		}
	}
}
