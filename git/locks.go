// Removing the lock files a killed git left in a repository, which fail every later git that needs
// them until they are gone.
package git

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// RemoveLocks deletes the lock files in the git directory gitDir (a bare repository, or a
// checkout's .git) that a killed git left behind. No git may be running in that repository: a
// running git's lock files look the same. Among the objects git locks only the commit-graph
// (objects/info) and the multi-pack-index (objects/pack); the loose objects' folders hold no locks
// and are skipped.
func RemoveLocks(gitDir string) error {
	objects := filepath.Join(gitDir, "objects")
	err := filepath.WalkDir(gitDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && filepath.Dir(path) == objects && entry.Name() != "info" && entry.Name() != "pack" {
			return filepath.SkipDir
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".lock") {
			return os.Remove(path)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("remove the lock files in %s: %w", gitDir, err)
	}
	return nil
}
