// Package temporary mints short-lived credentials for a connection, in place of
// the one it stores. It never answers with the stored one: what cannot be
// minted as asked is an error.
package temporary

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons-db/connection/plugin"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

const (
	// margin is how much longer than the command a credential is asked to last.
	margin = 2 * time.Minute
	// slack is how much of margin must be left once it is issued: the rest is
	// for the time that takes, and for a clock that is not this one.
	slack = time.Minute
)

// Request is a credential one command, file or hook needs.
type Request struct {
	// Reference is the connection, as the context resolves it.
	Reference string
	// Needed is how long the credential will be used without being renewed;
	// 0 when that is not known, or its holder renews it.
	Needed time.Duration
	// TTL is how long it must last, less slack; 0 is Needed and a margin, or the
	// least the type allows if that is longer.
	TTL time.Duration
	// Scope narrows it in the type's own terms. A field the type does not know
	// is an error.
	Scope json.RawMessage
	// Reason and Caller are for a plugin's audit trail.
	Reason, Caller string
}

// Credential is a minted credential, as a connection of the same type.
type Credential struct {
	Connection *models.Connection
	ExpiresAt  time.Time

	release func(ctx context.Context) error
}

// Revocable reports whether Release ends the credential at once, rather than
// leaving it to expire.
func (c *Credential) Revocable() bool { return c.release != nil }

// Release ends a revocable credential. Once it has, a second call does nothing;
// after an error, one tries again.
func (c *Credential) Release(ctx context.Context) error {
	if c == nil || c.release == nil {
		return nil
	}
	if err := c.release(ctx); err != nil {
		return err
	}
	c.release = nil
	return nil
}

// Usable reports whether the credential still lasts for needed.
func (c *Credential) Usable(now time.Time, needed time.Duration) bool {
	return c.ExpiresAt.Sub(now) >= needed+slack
}

// Minter mints for the types commons-db knows how to, and for those of plugins
// with the temporary capability.
type Minter struct {
	Plugins *plugin.Registry
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// types replaces the built-in ones in tests.
	types map[string]minting
}

// minting is how one type's credentials are made, and how long they can last.
type minting struct {
	min, max time.Duration
	mint     func(ctx dbcontext.Context, connection *models.Connection, ttl time.Duration, scope json.RawMessage) (*Credential, error)
}

// Request mints a credential.
func (m *Minter) Request(ctx dbcontext.Context, request Request) (*Credential, error) {
	credential, err := m.request(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("temporary credential for %s: %w", request.Reference, err)
	}
	lasts := credential.ExpiresAt.Sub(m.now())
	short := lasts < request.TTL-slack
	if !short && credential.Usable(m.now(), request.Needed) {
		return credential, nil
	}
	if err := credential.Release(ctx); err != nil {
		ctx.Logger.Warnf("release an unused temporary credential for %s: %v", request.Reference, err)
	}
	lasts = lasts.Round(time.Second)
	if short {
		return nil, fmt.Errorf("temporary credential for %s lasts %s, and ttl asks for %s: its issuer allows no more", request.Reference, lasts, request.TTL)
	}
	return nil, fmt.Errorf("temporary credential for %s lasts %s, and is needed for %s: use mode: proxied, whose proxy renews it, or a shorter timeout", request.Reference, lasts, request.Needed)
}

func (m *Minter) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}
	return m.Now()
}

func (m *Minter) request(ctx dbcontext.Context, request Request) (*Credential, error) {
	if reference, ok := m.Plugins.Owns(request.Reference); ok {
		info, err := m.Plugins.Info(ctx, reference.Type)
		if err != nil {
			return nil, err
		}
		if slices.Contains(info.Capabilities, plugin.CapabilityTemporary) {
			return m.fromPlugin(ctx, reference, request)
		}
	}
	connection, err := dbcontext.HydrateConnectionByURL(ctx, request.Reference)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, fmt.Errorf("the connection was not found")
	}
	types := m.types
	if types == nil {
		types = builtIn
	}
	how, ok := types[connection.Type]
	if !ok {
		return nil, plugin.Refuse(plugin.ReasonUnsupported, "nothing can mint one for a %s connection (only for %s)", connection.Type, strings.Join(names(types), ", "))
	}
	ttl, err := how.ttl(connection.Type, request)
	if err != nil {
		return nil, err
	}
	credential, err := how.mint(ctx, connection, ttl, request.Scope)
	if err != nil {
		return nil, err
	}
	minted := credential.Connection
	minted.ID, minted.Name, minted.Namespace, minted.Type = connection.ID, connection.Name, connection.Namespace, connection.Type
	minted.ExpiresAt = &credential.ExpiresAt
	return credential, nil
}

func (m *Minter) fromPlugin(ctx dbcontext.Context, reference plugin.Reference, request Request) (*Credential, error) {
	ttl := request.TTL
	if ttl == 0 {
		ttl = request.Needed + margin
	}
	connection, lease, err := m.Plugins.Request(ctx, plugin.CredentialRequest{Ref: request.Reference, TTLSeconds: int64(ttl.Seconds()),
		Scope: request.Scope, Reason: request.Reason, Caller: request.Caller})
	if err != nil {
		return nil, err
	}
	credential := &Credential{Connection: connection, ExpiresAt: lease.ExpiresAt}
	if lease.ID != "" {
		credential.release = func(ctx context.Context) error { return m.Plugins.Release(ctx, reference.Type, lease.ID) }
	}
	return credential, nil
}

func (how minting) ttl(typ string, request Request) (time.Duration, error) {
	if request.TTL == 0 {
		return min(max(request.Needed+margin, how.min), how.max), nil
	}
	if request.TTL < how.min || request.TTL > how.max {
		if how.min == how.max {
			return 0, fmt.Errorf("ttl: %s cannot be had, since a %s credential always lasts %s: leave ttl out", request.TTL, typ, how.min)
		}
		return 0, fmt.Errorf("ttl: %s cannot be had, since a %s credential lasts between %s and %s", request.TTL, typ, how.min, how.max)
	}
	return request.TTL, nil
}

func names(types map[string]minting) []string {
	all := make([]string, 0, len(types))
	for name := range types {
		all = append(all, name)
	}
	slices.Sort(all)
	return all
}
