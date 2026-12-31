package transfer

import (
	"context"
	"fmt"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

const (
	sourceSide      = "source"
	destinationSide = "destination"
)

// librarySchema returns the collection UUID of a library that records the verified schema, and otherwise refuses
// naming the library and what its Information table says. The code tells a client which side of the sync it is.
func librarySchema(ctx context.Context, q queryer, path, side string) (string, error) {
	records, _, err := rows(ctx, q, "Information")
	if err != nil {
		return "", fmt.Errorf("read the database version of the library at %s: %w", path, err)
	}
	refuse := func(problem string) error {
		return &progress.Error{Code: "sync_" + side + "_schema_unsupported", Cause: fmt.Errorf("the %s library at %s %s; sync requires Engine database version 3.0.2. Update the library with Engine DJ Desktop, then preview again", side, path, problem)}
	}
	var version [3]int64
	var uuid string
	recorded := len(records) == 1
	if recorded {
		uuid = str(records[0]["uuid"])
		for i, column := range []string{"schemaVersionMajor", "schemaVersionMinor", "schemaVersionPatch"} {
			value, ok := records[0][column].(int64)
			version[i], recorded = value, recorded && ok
		}
	}
	switch {
	case !recorded:
		return "", refuse("records no database version")
	case version != [3]int64{3, 0, 2}:
		return "", refuse(fmt.Sprintf("is database version %d.%d.%d", version[0], version[1], version[2]))
	case uuid == "":
		return "", refuse("records no database identifier")
	}
	return uuid, nil
}
