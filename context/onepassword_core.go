//go:build !wasm && (onepassword_bundled || onepassword_sideload)

package context

import (
	gocontext "context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// onePasswordLoadTime is what the first lookup gets to load the core, on top
	// of its own timeout: compiling 13 MB of WebAssembly takes seconds.
	onePasswordLoadTime = 30 * time.Second
	// maxOnePasswordSessions is how many service accounts stay signed in.
	maxOnePasswordSessions = 16
	// What 1Password's activity log shows for these reads.
	onePasswordIntegration        = "commons-db"
	onePasswordIntegrationVersion = "v1"
)

// onePassword is 1Password's WebAssembly core, run in this process.
var onePassword onePasswordClient = newOnePasswordCore(loadOnePasswordCore, onePasswordSessionsShareCore)

// onePasswordSignIn starts a session in a loaded core.
type onePasswordSignIn func(ctx gocontext.Context, token string) (onePasswordSession, error)

// onePasswordSession is one service account, signed in.
type onePasswordSession interface {
	resolve(ctx gocontext.Context, reference string) (string, error)
	vaults(ctx gocontext.Context) ([]OnePasswordVault, error)
	items(ctx gocontext.Context, vault string) ([]OnePasswordItem, error)
	item(ctx gocontext.Context, vault, item string) (onePasswordCoreItem, error)
}

// onePasswordCoreItem is what a field picker needs of an item; the values the
// core sends with it are not kept.
type onePasswordCoreItem struct {
	Fields []struct {
		ID        string  `json:"id"`
		Title     string  `json:"title"`
		SectionID *string `json:"sectionId"`
	} `json:"fields"`
	Sections []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"sections"`
}

// errOnePasswordSession marks an error after which a session cannot be used.
var errOnePasswordSession = errors.New("the 1password session ended")

// onePasswordCore loads the core once and gives an instance of it one call at a
// time, which is all it can take. Waiting for either ends with the caller's context.
type onePasswordCore struct {
	load func() (onePasswordSignIn, error)

	loaded atomic.Bool
	turn   chan struct{} // of every account, or nil when each has an instance of its own

	mu       sync.Mutex
	loading  *onePasswordLoad
	accounts map[string]*onePasswordAccount // by token fingerprint
}

// onePasswordAccount is a service account's session, nil before it signs in.
type onePasswordAccount struct {
	turn    chan struct{}
	session onePasswordSession // owned by turn
}

type onePasswordLoad struct {
	done   chan struct{}
	signIn onePasswordSignIn
	err    error
}

func newOnePasswordCore(load func() (onePasswordSignIn, error), shared bool) *onePasswordCore {
	core := &onePasswordCore{load: load, accounts: make(map[string]*onePasswordAccount)}
	if shared {
		core.turn = make(chan struct{}, 1)
	}
	return core
}

func (c *onePasswordCore) warmUp() time.Duration {
	if c.loaded.Load() {
		return 0
	}
	return onePasswordLoadTime
}

// ready waits for the core. A load goes on after its first caller gives up, and
// one that failed is tried again by the next caller.
func (c *onePasswordCore) ready(ctx gocontext.Context) (onePasswordSignIn, error) {
	c.mu.Lock()
	loading := c.loading
	if loading == nil {
		loading = &onePasswordLoad{done: make(chan struct{})}
		c.loading = loading
		go func() {
			loading.signIn, loading.err = c.load()
			if loading.err != nil {
				c.mu.Lock()
				c.loading = nil
				c.mu.Unlock()
			} else {
				c.loaded.Store(true)
			}
			close(loading.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-loading.done:
		return loading.signIn, loading.err
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for the 1password core to load: %w", ctx.Err())
	}
}

// account is token's, kept until there are too many. One that is dropped while
// in use ends with its last call.
func (c *onePasswordCore) account(token string) *onePasswordAccount {
	key := tokenFingerprint(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	account, known := c.accounts[key]
	if !known {
		if len(c.accounts) >= maxOnePasswordSessions {
			clear(c.accounts)
		}
		account = &onePasswordAccount{turn: c.turn}
		if account.turn == nil {
			account.turn = make(chan struct{}, 1)
		}
		c.accounts[key] = account
	}
	return account
}

// call runs use in the token's session, and once more in a new one when the
// session it had has ended.
func (c *onePasswordCore) call(ctx gocontext.Context, token string, use func(onePasswordSession) error) error {
	signIn, err := c.ready(ctx)
	if err != nil {
		return err
	}
	account := c.account(token)
	select {
	case account.turn <- struct{}{}:
		defer func() { <-account.turn }()
	case <-ctx.Done():
		return fmt.Errorf("waiting for another 1password lookup: %w", ctx.Err())
	}
	for {
		kept := account.session != nil
		if !kept {
			session, err := signIn(ctx, token)
			if err != nil {
				return onePasswordCoreError(ctx, "sign in to 1password", token, err)
			}
			account.session = session
		}
		if err = use(account.session); err == nil {
			return nil
		}
		ended := errors.Is(err, errOnePasswordSession) || ctx.Err() != nil
		if ended {
			account.session = nil
		}
		if !ended || !kept || ctx.Err() != nil {
			return onePasswordCoreError(ctx, "read 1password", token, err)
		}
	}
}

// onePasswordCoreError is err without the core's stack trace, and never with the
// token it was given.
func onePasswordCoreError(ctx gocontext.Context, action, token string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", action, ctx.Err())
	}
	message, _, _ := strings.Cut(err.Error(), "\nwasm stack trace")
	message = strings.TrimSuffix(message, " (recovered by wazero)")
	return fmt.Errorf("%s: %s", action, strings.ReplaceAll(message, token, "REDACTED"))
}

func (c *onePasswordCore) read(ctx Context, token, reference string) (value string, err error) {
	err = c.call(ctx, token, func(session onePasswordSession) error {
		value, err = session.resolve(ctx, reference)
		return err
	})
	return value, err
}

func (c *onePasswordCore) vaults(ctx Context, token string) (vaults []OnePasswordVault, err error) {
	err = c.call(ctx, token, func(session onePasswordSession) error {
		vaults, err = session.vaults(ctx)
		return err
	})
	return vaults, err
}

func (c *onePasswordCore) items(ctx Context, token, vault string) (items []OnePasswordItem, err error) {
	err = c.call(ctx, token, func(session onePasswordSession) error {
		items, err = session.items(ctx, vault)
		return err
	})
	return items, err
}

// fields refers to a field by the IDs of what it is in, which a rename or a
// character that a reference cannot hold does not break.
func (c *onePasswordCore) fields(ctx Context, token, vault, item string) ([]OnePasswordField, error) {
	var record onePasswordCoreItem
	if err := c.call(ctx, token, func(session onePasswordSession) (err error) {
		record, err = session.item(ctx, vault, item)
		return err
	}); err != nil {
		return nil, err
	}
	sections := make(map[string]string, len(record.Sections))
	for _, section := range record.Sections {
		sections[section.ID] = section.Title
	}
	fields := make([]OnePasswordField, 0, len(record.Fields))
	for _, field := range record.Fields {
		if field.ID == "" || field.Title == "" {
			continue
		}
		described := OnePasswordField{ID: field.ID, Label: field.Title, Reference: "op://" + vault + "/" + item + "/" + field.ID}
		if field.SectionID != nil && *field.SectionID != "" {
			described.Section = sections[*field.SectionID]
			described.Reference = "op://" + vault + "/" + item + "/" + *field.SectionID + "/" + field.ID
		}
		fields = append(fields, described)
	}
	return fields, nil
}
