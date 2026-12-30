package shell

import (
	"errors"
	"fmt"
	"os"
	osExec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	dbgit "github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons-db/workspace"
	"github.com/flanksource/commons/hash"
	"github.com/flanksource/commons/properties"
	"github.com/flanksource/commons/utils"
	"github.com/google/uuid"
	"github.com/samber/lo"
)

var checkoutLocks = utils.NamedLock{}

type SetupResult struct {
	Env   []string
	Cwd   string
	Extra map[string]any
	// Workspace is the git checkout Cwd belongs to, when the setup has one; it
	// snapshots, syncs and diffs the run's working state.
	Workspace       *workspace.Workspace
	Artifacts       []Artifact
	Cleanup         func() error
	sensitiveValues []string
}

type Setup struct {
	Cwd         string                     `json:"cwd,omitempty" yaml:"cwd,omitempty"`
	BaseDir     string                     `json:"baseDir,omitempty" yaml:"baseDir,omitempty"`
	DotEnv      []string                   `json:"dotenv,omitempty" yaml:"dotenv,omitempty"`
	EnvVars     []types.EnvVar             `json:"envVars,omitempty" yaml:"envVars,omitempty"`
	Checkout    *Checkout                  `json:"checkout,omitempty" yaml:"checkout,omitempty"`
	Connections connection.ExecConnections `json:"connections,omitempty" yaml:"connections,omitempty"`
	Env         []string                   `json:"-" yaml:"-"`
	Patch       string                     `json:"patch,omitempty" yaml:"patch,omitempty"`
}

type Checkout struct {
	Mode       CheckoutMode `json:"mode,omitempty" yaml:"mode,omitempty"`
	URL        string       `json:"url,omitempty" yaml:"url,omitempty"`
	Path       string       `json:"path,omitempty" yaml:"path,omitempty"`
	Connection string       `json:"connection,omitempty" yaml:"connection,omitempty"`
	Ref        string       `json:"ref,omitempty" yaml:"ref,omitempty"`
	Depth      *int         `json:"depth,omitempty" yaml:"depth,omitempty"`
	// Since is a commit-ish. When set, the merge-base diff against HEAD is
	// folded into the reported `dirtyFiles`. Purely informational — it has no
	// bearing on what the worktree contains.
	Since string `json:"since,omitempty" yaml:"since,omitempty"`
	// Deprecated: no-op, retained so existing configs keep parsing. What a new
	// worktree contains is controlled by Worktree.Uncommitted and
	// Worktree.Ignored; dirtyFiles reporting is controlled by Since.
	Dirty    *Dirty    `json:"dirty,omitempty" yaml:"dirty,omitempty"`
	Worktree *Worktree `json:"worktree,omitempty" yaml:"worktree,omitempty"`
}

// Deprecated: no-op. See Checkout.Dirty.
type Dirty struct {
	Stash StashMode `json:"stash,omitempty" yaml:"stash,omitempty"`
	Since string    `json:"since,omitempty" yaml:"since,omitempty"`
}

// Deprecated: no-op. See Checkout.Dirty.
type StashMode string

// Deprecated: no-op. See Checkout.Dirty.
const (
	StashNone      StashMode = "none"
	StashUntracked StashMode = "untracked"
	StashUnstaged  StashMode = "unstaged"
	StashStaged    StashMode = "staged"
	StashAll       StashMode = "all"
)

type CheckoutMode string

const (
	CheckoutNone   CheckoutMode = "none"
	CheckoutLocal  CheckoutMode = "local"
	CheckoutRemote CheckoutMode = "remote"
)

type Worktree struct {
	Mode   WorktreeMode `json:"mode,omitempty" yaml:"mode,omitempty"`
	Prefix string       `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	Base   string       `json:"base,omitempty" yaml:"base,omitempty"`
	// Path is the directory of an `existing` worktree, or where a `branch` mode
	// worktree is added (default: a generated directory).
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
	Keep bool   `json:"keep,omitempty" yaml:"keep,omitempty"`
	// Branch is the existing branch a `branch` mode worktree checks out.
	Branch string `json:"branch,omitempty" yaml:"branch,omitempty"`

	// Uncommitted controls whether staged, unstaged and untracked changes are
	// carried from the source repo into the new worktree. Nothing is ever
	// stashed — the source repo is never mutated.
	Uncommitted CloneMode `json:"uncommitted,omitempty" yaml:"uncommitted,omitempty"`
	// Ignored controls whether gitignored content (node_modules/, .env, build
	// caches) is copied into the new worktree. `git worktree add` never brings
	// it, so without this the worktree is missing everything .gitignore hides.
	Ignored CloneMode `json:"ignored,omitempty" yaml:"ignored,omitempty"`
}

// CloneMode says what a new worktree ends up containing. It describes the
// destination, not a mechanism applied to the source.
type CloneMode string

const (
	CloneClone CloneMode = "clone"
	CloneSkip  CloneMode = "skip"
)

func (c CloneMode) IsClone() bool { return c == CloneClone }

type WorktreeMode string

const (
	WorktreeNone     WorktreeMode = "none"
	WorktreeNew      WorktreeMode = "new"
	WorktreeExisting WorktreeMode = "existing"
	// WorktreeBranch adds a worktree that checks out an existing Branch as-is,
	// e.g. to continue on the branch an earlier run left behind.
	WorktreeBranch WorktreeMode = "branch"
)

// ApplyDefaults fills in the worktree defaults and returns any downgrade
// warnings the caller should surface. Callers opt in explicitly — Prepare does
// not call it, so an unset Worktree keeps git's own fallbacks.
//
// Defaults: base=HEAD, ignored=clone, uncommitted=clone when base is HEAD.
// Uncommitted work is a diff against *your* HEAD; replaying it onto a worktree
// branched elsewhere applies to the wrong context, so a non-HEAD base degrades
// uncommitted to skip unless it was set explicitly.
func (w *Worktree) ApplyDefaults() []string {
	if w == nil || w.Mode == "" || w.Mode == WorktreeNone {
		return nil
	}

	// An existing branch is not branched from HEAD, so the source's
	// work-in-progress never belongs on it.
	if w.Mode == WorktreeBranch {
		if w.Ignored == "" {
			w.Ignored = CloneClone
		}
		if w.Uncommitted == "" {
			w.Uncommitted = CloneSkip
		}
		return nil
	}

	var warnings []string
	if strings.TrimSpace(w.Base) == "" {
		w.Base = "HEAD"
	}
	if w.Ignored == "" {
		w.Ignored = CloneClone
	}
	if w.Uncommitted == "" {
		if w.Base == "HEAD" {
			w.Uncommitted = CloneClone
		} else {
			w.Uncommitted = CloneSkip
			warnings = append(warnings, fmt.Sprintf(
				"worktree.base=%s is not HEAD; defaulting uncommitted: skip — set uncommitted: clone to force", w.Base))
		}
	}
	return warnings
}

// Prepare runs the setup, anchoring relative branch worktree paths to the
// process working directory, as Setup.Resolve does with an empty base.
func Prepare(ctx context.Context, setup *Setup) (*SetupResult, error) {
	if setup == nil {
		setup = &Setup{}
	}
	if err := validateSetupPatch(setup); err != nil {
		return nil, err
	}
	resolved := *setup
	if checkout := setup.Checkout; checkout != nil && checkout.Mode != CheckoutNone {
		if wt := checkout.Worktree; wt != nil && wt.Mode == WorktreeBranch {
			path := strings.TrimSpace(wt.Path)
			if path != "" && !filepath.IsAbs(path) {
				abs, err := filepath.Abs(path)
				if err != nil {
					return nil, fmt.Errorf("resolve branch worktree path %q: %w", path, err)
				}
				worktree := *wt
				worktree.Path = abs
				resolvedCheckout := *checkout
				resolvedCheckout.Worktree = &worktree
				resolved.Checkout = &resolvedCheckout
			}
		}
	}
	result, err := SetupEnv(ctx, resolved.ToExec())
	if err != nil {
		return nil, err
	}
	if err := applySetupPatch(ctx, setup, result); err != nil {
		return nil, cleanupSetupFailure(err, result.Cleanup)
	}
	return result, nil
}

func (s Setup) ToExec() *Exec {
	return &Exec{
		Connections: s.Connections,
		Checkout:    s.Checkout.toGitConnection(s.Cwd),
		EnvVars:     s.EnvVars,
		DotEnv:      s.DotEnv,
		Chroot:      s.Cwd,
		BaseDir:     s.BaseDir,
	}
}

// IsLocal reports whether the checkout uses a local repository as its source.
func (c *Checkout) IsLocal() bool {
	return c.effectiveMode() == CheckoutLocal
}

// Relocates reports whether setup selects a checkout, including a local one.
func (c *Checkout) Relocates() bool {
	return c.effectiveMode() != CheckoutNone
}

func (c *Checkout) effectiveMode() CheckoutMode {
	if c == nil {
		return CheckoutNone
	}
	switch {
	case c.Mode != "":
		return c.Mode
	case c.URL != "" || c.Connection != "":
		return CheckoutRemote
	case c.Path != "" || c.Worktree.toGitWorktree() != nil:
		return CheckoutLocal
	default:
		return CheckoutNone
	}
}

func (c *Checkout) toGitConnection(cwd string) *connection.GitConnection {
	mode := c.effectiveMode()
	if mode == CheckoutNone {
		return nil
	}

	git := &connection.GitConnection{
		Connection: c.Connection,
		Branch:     c.Ref,
		Depth:      c.Depth,
		Since:      c.Since,
	}
	switch mode {
	case CheckoutRemote:
		git.URL = c.URL
	case CheckoutLocal:
		git.Path = c.Path
		if git.Path == "" {
			git.Path = cwd
		}
	}

	if c.Worktree != nil {
		if wt := c.Worktree.toGitWorktree(); wt != nil {
			if c.Worktree.Mode == WorktreeExisting {
				git.Path = c.Worktree.Path
				git.Worktree = nil
			} else {
				git.Worktree = wt
			}
		}
	}
	return git
}

func (w *Worktree) toGitWorktree() *connection.GitWorktree {
	if w == nil || w.Mode == "" || w.Mode == WorktreeNone {
		return nil
	}
	if w.Mode == WorktreeExisting {
		if strings.TrimSpace(w.Path) == "" {
			return nil
		}
		return &connection.GitWorktree{Path: w.Path}
	}
	wt := &connection.GitWorktree{
		Enabled:     true,
		Prefix:      w.Prefix,
		Base:        w.Base,
		Keep:        w.Keep,
		Uncommitted: w.Uncommitted.IsClone(),
		Ignored:     w.Ignored.IsClone(),
	}
	if w.Mode == WorktreeBranch {
		wt.Branch, wt.Existing, wt.Path = w.Branch, true, w.Path
	}
	return wt
}

func SetupEnv(ctx context.Context, exec *Exec) (*SetupResult, error) {
	if exec == nil {
		exec = &Exec{}
	}
	if err := normalizeBaseDir(exec); err != nil {
		return nil, err
	}

	envParams, workspaceCleanup, err := prepareEnvironment(ctx, exec)
	if err != nil {
		return nil, err
	}

	cwd := envParams.mountPoint
	if cwd == "" {
		cwd, err = defaultCommandDir(*exec)
		if err != nil {
			return nil, cleanupSetupFailure(err, workspaceCleanup)
		}
	}

	envs, sensitiveValues, err := buildEnv(*exec, envParams.envs)
	if err != nil {
		return nil, cleanupSetupFailure(err, workspaceCleanup)
	}
	sensitiveValues = append(sensitiveValues, envParams.sensitiveValues...)

	cmd := osExec.CommandContext(ctx, "true")
	// Connection setup writes its credential files under cmd.Dir.
	cmd.Dir = cwd
	if exec.CredentialsDir != "" {
		// Relative credential paths would not resolve from the command's Cwd.
		if cmd.Dir, err = filepath.Abs(exec.CredentialsDir); err != nil {
			return nil, cleanupSetupFailure(fmt.Errorf("error getting absolute path for credentials directory: %w", err), workspaceCleanup)
		}
		if err := createCredentialsDir(cmd.Dir); err != nil {
			return nil, cleanupSetupFailure(fmt.Errorf("create credentials directory: %w", err), workspaceCleanup)
		}
	}
	cmd.Env = envs

	setupResult, err := connection.SetupConnection(ctx, exec.Connections, cmd)
	if err != nil {
		return nil, ctx.Oops().Wrap(cleanupSetupFailure(err, workspaceCleanup))
	}
	sensitiveValues = append(sensitiveValues, connectionSensitiveValues(exec.Connections)...)

	cleanup := cleanupAll(workspaceCleanup, func() error {
		if waitBeforeCleanup := ctx.Properties().Duration("shell.connection.wait_before_cleanup", 0); waitBeforeCleanup > 0 {
			time.Sleep(waitBeforeCleanup)
		}
		if setupResult.Cleanup == nil {
			return nil
		}
		return setupResult.Cleanup()
	})

	sensitiveValues = append(sensitiveValues, addedEnvironmentValues(envs, cmd.Env)...)
	return &SetupResult{
		Env:             mergeEnvSlices(cmd.Env),
		Cwd:             cwd,
		Extra:           envParams.extra,
		Workspace:       envParams.workspace,
		Artifacts:       exec.Artifacts,
		Cleanup:         cleanup,
		sensitiveValues: uniqueValues(sensitiveValues),
	}, nil
}

// createCredentialsDir creates dir if it is missing, and no directory above it.
func createCredentialsDir(dir string) error {
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return err
	}
	return errors.Join(parent.MkdirAll(filepath.Base(dir), 0o700), parent.Close())
}

func cleanupSetupFailure(setupErr error, cleanups ...func() error) error {
	if cleanupErr := cleanupAll(cleanups...)(); cleanupErr != nil {
		return errors.Join(setupErr, cleanupErr)
	}
	return setupErr
}

func normalizeBaseDir(exec *Exec) error {
	if exec.BaseDir == "" {
		exec.BaseDir = ".shell"
	}
	abs, err := filepath.Abs(exec.BaseDir)
	if err != nil {
		return fmt.Errorf("error getting absolute path for base directory: %w", err)
	}
	exec.BaseDir = abs
	return nil
}

func defaultCommandDir(exec Exec) (string, error) {
	if exec.Chroot != "" {
		chroot, err := filepath.Abs(exec.Chroot)
		if err != nil {
			return "", err
		}
		stat, err := os.Stat(chroot)
		if err != nil {
			return "", err
		}
		if !stat.IsDir() {
			return "", fmt.Errorf("%s is not a directory", chroot)
		}
		return chroot, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	base := properties.String(exec.BaseDir, "shell.tmp.dir")
	if base == "" {
		base = filepath.Join(cwd, ".shell")
	}
	cmdDir := filepath.Join(base, "tmp", uuid.New().String())
	if err := os.MkdirAll(cmdDir, 0700); err != nil {
		return "", err
	}
	return cmdDir, nil
}

func prepareEnvironment(ctx context.Context, exec *Exec) (*commandContext, func() error, error) {
	result := commandContext{
		extra:           make(map[string]any),
		envs:            slices.Clone(exec.PublicEnv),
		sensitiveValues: slices.Clone(exec.Sensitive),
	}

	for _, env := range exec.EnvVars {
		val, err := ctx.GetEnvValueFromCache(env, ctx.GetNamespace())
		if err != nil {
			return nil, nil, fmt.Errorf("error fetching env value (name=%s): %w", env.Name, err)
		}
		result.envs = append(result.envs, fmt.Sprintf("%s=%s", env.Name, val))
		result.sensitiveValues = append(result.sensitiveValues, val)
	}

	if exec.Checkout == nil {
		return &result, nil, nil
	}

	checkout := *exec.Checkout
	if err := checkout.HydrateConnection(ctx); err != nil {
		return nil, nil, fmt.Errorf("error hydrating connection: %w", err)
	}

	ws, extra, err := prepareCheckout(ctx, exec.BaseDir, &checkout)
	if err != nil {
		return nil, nil, err
	}
	result.mountPoint = ws.Dir
	result.workspace = ws
	for k, v := range extra {
		result.extra[k] = v
	}
	return &result, ws.Release, nil
}

func prepareRemoteCheckout(ctx context.Context, baseDir string, checkout *connection.GitConnection) (string, map[string]any, error) {
	if checkout.URL == "" {
		return "", nil, fmt.Errorf("checkout.url is required when checkout.path is empty")
	}

	var mountPoint string
	if dir := lo.FromPtr(checkout.Destination); dir != "" {
		if filepath.IsAbs(dir) {
			mountPoint = dir
		} else {
			mountPoint = filepath.Join(baseDir, dir)
		}
	} else {
		mountPoint = filepath.Join(baseDir, "checkout", hash.Sha256Hex(checkout.URL))
	}

	lock := checkoutLocks.TryLock(mountPoint, 5*time.Minute)
	if lock == nil {
		return "", nil, fmt.Errorf("failed to acquire checkout lock for %s", mountPoint)
	}
	defer lock.Release()

	repo, err := checkout.Repository()
	if err != nil {
		return "", nil, err
	}
	options, err := checkout.CloneOptions(mountPoint)
	if err != nil {
		return "", nil, err
	}
	ref, err := dbgit.Clone(ctx, repo, options)
	if err != nil {
		return "", nil, err
	}
	return mountPoint, map[string]any{"git": repo.URL.Short(), "commit": ref.SHA}, nil
}

func cleanupAll(cleanups ...func() error) func() error {
	return func() error {
		failures := 0
		for i := len(cleanups) - 1; i >= 0; i-- {
			if cleanups[i] == nil {
				continue
			}
			if err := cleanups[i](); err != nil {
				failures++
			}
		}
		if failures > 0 {
			return fmt.Errorf("%d cleanup operations failed", failures)
		}
		return nil
	}
}
