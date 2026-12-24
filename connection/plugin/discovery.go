package plugin

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/query/schema"
)

const (
	// DirVariable lists the directories searched before $PATH.
	DirVariable = "CONNECTION_PLUGINS_DIR"
	prefix      = "connection-"
)

var typeName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// SearchPath is where Discover looks: two path lists, Dirs first.
type SearchPath struct {
	Dirs, Path string
}

// DefaultSearchPath is this process's own CONNECTION_PLUGINS_DIR and $PATH.
func DefaultSearchPath() SearchPath {
	return SearchPath{Dirs: os.Getenv(DirVariable), Path: os.Getenv("PATH")}
}

// Binary is an executable that adds a connection type.
type Binary struct {
	Type string
	Path string
	// Hidden are other executables for the same type, later in the search path.
	Hidden []string
	// Problem is why the plugin cannot be used; "" when it can.
	Problem string
}

// Discover finds the connection-<type> executables in search, by type. The
// first of a type wins. It runs none of them, and skips relative directories,
// which would let the working directory add a plugin.
func Discover(search SearchPath) []Binary {
	found := map[string]*Binary{}
	var searched []string
	for _, dir := range slices.Concat(filepath.SplitList(search.Dirs), filepath.SplitList(search.Path)) {
		if !filepath.IsAbs(dir) || slices.Contains(searched, filepath.Clean(dir)) {
			continue
		}
		searched = append(searched, filepath.Clean(dir))
		files, err := os.ReadDir(dir)
		if err != nil {
			continue // a search path may name directories that do not exist
		}
		for _, file := range files {
			typ, path := pluginType(file.Name()), filepath.Join(dir, file.Name())
			if typ == "" || !executable(path) {
				continue
			}
			if first, ok := found[typ]; !ok {
				found[typ] = &Binary{Type: typ, Path: path, Problem: clash(typ)}
			} else if !sameFile(first.Path, path) {
				first.Hidden = append(first.Hidden, path)
			}
		}
	}
	binaries := make([]Binary, 0, len(found))
	for _, binary := range found {
		binaries = append(binaries, *binary)
	}
	slices.SortFunc(binaries, func(a, b Binary) int { return strings.Compare(a.Type, b.Type) })
	return binaries
}

func pluginType(file string) string {
	if runtime.GOOS == "windows" {
		file = strings.TrimSuffix(file, ".exe")
	}
	typ, ok := strings.CutPrefix(file, prefix)
	if !ok || !typeName.MatchString(typ) {
		return ""
	}
	return typ
}

func clash(typ string) string {
	if builtIn := strings.ReplaceAll(typ, "-", "_"); slices.Contains(schema.ConnectionTypes(), builtIn) {
		return "connection type " + builtIn + " is built in, and a plugin cannot replace it"
	}
	return ""
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0)
}

func sameFile(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}
