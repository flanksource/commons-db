package plugin

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// Family is one sort of plugin: the executables whose names start with Prefix.
type Family struct {
	// Prefix comes before the type in an executable's name, such as "connection-".
	Prefix string
	// DirVariable names the variable listing the directories searched before $PATH.
	DirVariable string
	// Problem is why a plugin may not add typ, such as a built-in of that name; ""
	// when it may. Nil allows every type.
	Problem func(typ string) string
}

var typeName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// SearchPath is where Discover looks: two path lists, Dirs first.
type SearchPath struct {
	Dirs, Path string
}

// SearchPath is this process's own DirVariable and $PATH.
func (f Family) SearchPath() SearchPath {
	return SearchPath{Dirs: os.Getenv(f.DirVariable), Path: os.Getenv("PATH")}
}

// Binary is an executable that adds a type.
type Binary struct {
	Type string
	Path string
	// Hidden are other executables for the same type, later in the search path.
	Hidden []string
	// Problem is why the plugin cannot be used; "" when it can.
	Problem string
}

// Discover finds the family's executables in search, by type. The first of a
// type wins. It runs none of them, and skips relative directories,
// which would let the working directory add a plugin.
func (f Family) Discover(search SearchPath) []Binary {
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
			typ, path := f.typeOf(file.Name()), filepath.Join(dir, file.Name())
			if typ == "" || !executable(path) {
				continue
			}
			if first, ok := found[typ]; !ok {
				found[typ] = &Binary{Type: typ, Path: path, Problem: f.problem(typ)}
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

func (f Family) typeOf(file string) string {
	if runtime.GOOS == "windows" {
		file = strings.TrimSuffix(file, ".exe")
	}
	typ, ok := strings.CutPrefix(file, f.Prefix)
	if !ok || !typeName.MatchString(typ) {
		return ""
	}
	return typ
}

func (f Family) problem(typ string) string {
	if f.Problem == nil {
		return ""
	}
	return f.Problem(typ)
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
