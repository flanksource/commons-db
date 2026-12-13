// Command report builds the binsize consumer once per variant and prints, as
// a markdown table, what each optional recordstore format costs a consumer:
// a full rebuild (every package recompiled, as a cold cache does), a relink
// (an edit to the consumer's own code), the stripped binary's size, the
// packages and modules linked beyond the baseline, and whether the variant
// still builds without cgo.
//
//	cd recordstore/duckdb && GOWORK=off go run ./internal/binsize/report
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type variant struct{ name, tags string }

var variants = []variant{
	{"baseline: ndjson + sqlite", ""},
	{"+ parquet (arrow-go)", "parquet"},
	{"+ parquet (DuckDB)", "duckdbparquet"},
	{"+ DuckDB backend", "duckdb"},
	{"+ DuckDB backend + parquet (DuckDB)", "duckdb,duckdbparquet"},
}

const pkg = "./internal/binsize"

type measured struct {
	variant
	full, relink time.Duration
	size         int64
	packages     int
	modules      []string
	noCgo        bool
}

func main() {
	relinks := flag.Int("relinks", 3, "relinks per variant; the fastest counts")
	out := flag.String("out", ".tmp/binsize", "directory for the built binaries")
	flag.Parse()
	must(os.MkdirAll(*out, 0o755))

	var results []measured
	for _, v := range variants {
		binary := filepath.Join(*out, "baseline")
		if v.tags != "" {
			binary = filepath.Join(*out, strings.ReplaceAll(v.tags, ",", "-"))
		}
		m := measured{variant: v}
		m.full = timed(build(v.tags, binary, "-a"))
		m.relink = timed(build(v.tags, binary))
		for range *relinks - 1 {
			m.relink = min(m.relink, timed(build(v.tags, binary)))
		}
		info, err := os.Stat(binary)
		must(err)
		m.size = info.Size()
		m.packages = len(strings.Fields(output(command("go", "list", "-deps", "-tags", v.tags, pkg))))
		m.modules = modules(binary)
		noCgo := build(v.tags, filepath.Join(*out, "nocgo"))
		noCgo.Env = append(os.Environ(), "CGO_ENABLED=0")
		m.noCgo = noCgo.Run() == nil
		results = append(results, m)
		fmt.Fprintf(os.Stderr, "%-38s built in %s\n", v.name, m.full.Round(time.Second))
	}
	report(results)
}

func build(tags, binary string, extra ...string) *exec.Cmd {
	args := append([]string{"build"}, extra...)
	args = append(args, "-trimpath", "-ldflags=-s -w", "-tags", tags, "-o", binary, pkg)
	return command("go", args...)
}

func command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
	return cmd
}

func timed(cmd *exec.Cmd) time.Duration {
	start := time.Now()
	must(cmd.Run())
	return time.Since(start)
}

func output(cmd *exec.Cmd) string {
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	must(cmd.Run())
	return stdout.String()
}

// modules is every dependency module the binary records.
func modules(binary string) []string {
	var found []string
	for _, line := range strings.Split(output(command("go", "version", "-m", binary)), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "dep" {
			found = append(found, fields[1])
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func report(results []measured) {
	base := results[0]
	fmt.Println("| variant | full rebuild | relink | binary | Δ binary | packages | new modules | CGO_ENABLED=0 |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---|---|")
	for _, m := range results {
		var added []string
		for _, module := range m.modules {
			if !slices.Contains(base.modules, module) {
				added = append(added, strings.TrimPrefix(module, "github.com/"))
			}
		}
		noCgo := "builds"
		if !m.noCgo {
			noCgo = "**fails**"
		}
		fmt.Printf("| %s | %s | %s | %.1f MiB | %+.1f MiB | %d (%+d) | %s | %s |\n", m.name,
			m.full.Round(100*time.Millisecond), m.relink.Round(10*time.Millisecond), mib(m.size), mib(m.size-base.size),
			m.packages, m.packages-base.packages, strings.Join(added, ", "), noCgo)
	}
}

func mib(bytes int64) float64 { return float64(bytes) / (1 << 20) }

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
