package git

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	gitcommand "github.com/flanksource/commons-db/git/internal/command"
	"github.com/flanksource/commons-db/git/readcache"
)

// gitFeature is the oldest git release that supports a command a caller runs.
type gitFeature struct {
	name         string
	major, minor int
}

var (
	// gitBaseline covers every command run without its own gate.
	gitBaseline              = gitFeature{"maintenance run and --end-of-options", 2, 29}
	gitRevListDiskUsage      = gitFeature{"rev-list --disk-usage", 2, 31}
	gitWorktreeListNUL       = gitFeature{"worktree list --porcelain -z", 2, 36}
	gitCatFileBatchCommand   = gitFeature{"cat-file --batch-command -Z", 2, 38}
	gitMergeTreeNameOnly     = gitFeature{"merge-tree --write-tree --name-only", 2, 40}
	gitBlameRevisionContents = gitFeature{"blame --contents with a revision", 2, 42}
)

var (
	gitVersionPattern = regexp.MustCompile(`git version (\d+)\.(\d+)`)
	gitCheck          = &readcache.Cache{Store: &readcache.Memory{}}
)

// command is one git invocation. args never carry credentials: those travel
// in env (see commandEnv).
type command struct {
	dir   string
	env   []string
	stdin []byte
	// stdout, when set, receives git's output as it is written; run then returns none.
	stdout io.Writer
	args   []string
	// progress, when set, receives the progress meter git writes to stderr;
	// the remaining stderr still annotates a failure.
	progress func(FetchProgress)
}

// requireGit fails when the git on PATH is older than gitBaseline.
func requireGit(ctx context.Context) error {
	return requireGitFeature(ctx, gitBaseline)
}

// requireGitFeature fails when the git on PATH is older than feature needs.
// `git version` is retained per executable search path.
func requireGitFeature(ctx context.Context, feature gitFeature) error {
	output, err := gitCheck.Load(readcache.WithMetadata(ctx, readcache.Metadata{Operation: "version", Internal: true}), os.Getenv("PATH"), 24*time.Hour, func(ctx context.Context) ([]byte, error) {
		result, err := gitcommand.Run(ctx, gitcommand.Options{Args: []string{"version"}})
		if err != nil {
			return nil, fmt.Errorf("git binary >= %d.%d is required: %w", gitBaseline.major, gitBaseline.minor, err)
		}
		return result.Output, nil
	})
	if err != nil {
		return err
	}
	return checkGitVersion(output, feature)
}

// RecommendedVersion is the oldest git that runs every command this package
// uses, and the newest feature that needs it; older releases down to the
// baseline work except for the commands whose feature they lack.
func RecommendedVersion() (major, minor int, feature string) {
	newest := gitBaseline
	for _, f := range []gitFeature{gitRevListDiskUsage, gitWorktreeListNUL, gitCatFileBatchCommand, gitMergeTreeNameOnly, gitBlameRevisionContents} {
		if f.major > newest.major || f.major == newest.major && f.minor > newest.minor {
			newest = f
		}
	}
	return newest.major, newest.minor, newest.name
}

// ParseVersion reads major and minor from `git version` output.
func ParseVersion(output []byte) (major, minor int, err error) {
	match := gitVersionPattern.FindStringSubmatch(string(output))
	if match == nil {
		return 0, 0, fmt.Errorf("cannot read git version from %q", strings.TrimSpace(string(output)))
	}
	major, _ = strconv.Atoi(match[1])
	minor, _ = strconv.Atoi(match[2])
	return major, minor, nil
}

// checkGitVersion fails when `git version` output names a release older than feature.
func checkGitVersion(output []byte, feature gitFeature) error {
	major, minor, err := ParseVersion(output)
	if err != nil {
		return err
	}
	if major < feature.major || (major == feature.major && minor < feature.minor) {
		return fmt.Errorf("git %d.%d is too old for %s: >= %d.%d is required", major, minor, feature.name, feature.major, feature.minor)
	}
	return nil
}

// run executes git and returns its trimmed stdout. A failure names the
// subcommand and carries git's stderr with URL user info redacted.
func run(ctx context.Context, c command) (string, error) {
	out, err := runBytes(ctx, c)
	// Only trailing whitespace is trimmed: porcelain status lines start with a
	// significant space.
	return strings.TrimRight(string(out), " \r\n"), err
}

// runBytes executes git like run and returns its stdout untouched, for blob
// content whose trailing whitespace is significant.
func runBytes(ctx context.Context, c command) (out []byte, err error) {
	var result gitcommand.Result
	if err := requireGit(ctx); err != nil {
		return nil, err
	}
	options := gitcommand.Options{Directory: c.dir, Environment: c.env, Input: c.stdin, Args: c.args, Stdout: c.stdout}
	var meter *progressWriter
	if c.progress != nil {
		meter = &progressWriter{onProgress: c.progress}
		options.Stderr = meter
	}
	result, err = gitcommand.Run(ctx, options)
	if meter != nil {
		meter.flush()
		result.Stderr = meter.other.String()
	}
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(c.args, " "), err, Redact(strings.TrimSpace(result.Stderr)))
	}
	return result.Output, nil
}

// startGitTiming returns the finish func of one git operation. A subprocess
// passes its subcommand and finished state, so its CPU and block IO land on
// the "git" metric and on a per-subcommand "git_<subcommand>" metric; go-git
// operations pass "" and nil.
func startGitTiming(ctx context.Context, operation string) func(err error, subcommand string, state *os.ProcessState) {
	return gitcommand.StartTiming(ctx, operation)
}

// baseEnv is the process environment minus inherited git steering, with
// prompts disabled, messages in a stable locale, no system or global config
// file, and isolatedConfig plus pairs as GIT_CONFIG_COUNT entries.
func baseEnv(pairs ...configPair) []string {
	config := make([]gitcommand.Config, len(pairs))
	for index, pair := range pairs {
		config[index] = gitcommand.Config{Key: pair.key, Value: pair.value}
	}
	return gitcommand.Environment(config...)
}
