package profiles

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/flanksource/commons-db/query"
)

// MoveToFiles writes the database's profiles to target and removes each row it
// wrote, so a profile deleted from the files later does not come back. A file
// always wins: a row that differs from the file of the same name, or that no
// longer validates, stays in the database and is returned as skipped.
func MoveToFiles(ctx context.Context, source *DBStore, target *FileStore) (skipped []error, err error) {
	rows, err := source.List(ctx)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	files, err := target.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if existing, err := findProfile(files, row.Name); err == nil {
			same, err := sameProfile(existing, row)
			if err != nil {
				return skipped, err
			}
			if !same {
				skipped = append(skipped, fmt.Errorf("profile %q in the database differs from the %q file in %s; the file is used", row.Name, existing.Name, target.Dir))
				continue
			}
		} else if _, _, err := validateProfile(row); err != nil {
			skipped = append(skipped, fmt.Errorf("profile %q in the database is not valid: %w", row.Name, err))
			continue
		} else if err := target.Save(ctx, row); err != nil {
			return skipped, err
		}
		if err := source.Delete(ctx, row.Name); err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

func sameProfile(a, b query.Profile) (bool, error) {
	left, err := json.Marshal(a.Authored())
	if err != nil {
		return false, fmt.Errorf("marshal profile %q: %w", a.Name, err)
	}
	right, err := json.Marshal(b.Authored())
	if err != nil {
		return false, fmt.Errorf("marshal profile %q: %w", b.Name, err)
	}
	return bytes.Equal(left, right), nil
}
