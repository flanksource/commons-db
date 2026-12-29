package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/flanksource/commons-db/plugin"
)

// SignInState is what is known of the login a connection uses.
type SignInState string

const (
	SignedIn SignInState = "signed_in"
	// SignInRequired is a login that no longer works, or was never made.
	SignInRequired SignInState = "required"
	// SignInUnknown is a login that could not be checked, such as when its
	// server does not answer. Signing in again might not help.
	SignInUnknown SignInState = "unknown"
	SignInPending SignInState = "pending"
	SignInFailed  SignInState = "failed"
)

// SignInStatus is the state of a login, and never its credential.
type SignInStatus struct {
	State SignInState `json:"state"`
	// User is who is signed in, when known.
	User string `json:"user,omitempty"`
	// Message is why the state is not SignedIn.
	Message string `json:"message,omitempty"`
	// Command signs in from a terminal.
	Command string `json:"command,omitempty"`
}

// SignIn is a login a person finishes in a browser on the plugin's own machine.
type SignIn struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type SignInPollRequest struct {
	Ref string `json:"ref"`
	ID  string `json:"id"`
}

// SignIner is a type whose connections use a login a person makes.
type SignIner interface {
	// SignInStatus is SignedIn, SignInRequired or SignInUnknown.
	SignInStatus(ctx context.Context, reference Reference) (SignInStatus, error)
	// StartSignIn returns at once, and the login is saved when it is finished.
	StartSignIn(ctx context.Context, reference Reference) (SignIn, error)
	// PollSignIn is SignInPending, SignedIn or SignInFailed.
	PollSignIn(ctx context.Context, reference Reference, id string) (SignInStatus, error)
}

func handleSignIn(ctx context.Context, provider Provider, signIner SignIner, method string, params json.RawMessage) (any, error) {
	return plugin.With(params, func(request SignInPollRequest) (any, error) {
		return referring(provider, request.Ref, func(reference Reference) (any, error) {
			switch method {
			case MethodSignInStatus:
				return signIner.SignInStatus(ctx, reference)
			case MethodSignInStart:
				return signIner.StartSignIn(ctx, reference)
			default:
				return signIner.PollSignIn(ctx, reference, request.ID)
			}
		})
	})
}

// SignInStatus checks the login reference uses.
func (r *Registry) SignInStatus(ctx context.Context, reference Reference) (SignInStatus, error) {
	return r.signIn(ctx, reference, MethodSignInStatus, ReferenceRequest{Ref: reference.String()}, SignedIn, SignInRequired, SignInUnknown)
}

// PollSignIn is how the sign-in StartSignIn answered as id is going.
func (r *Registry) PollSignIn(ctx context.Context, reference Reference, id string) (SignInStatus, error) {
	return r.signIn(ctx, reference, MethodSignInPoll, SignInPollRequest{Ref: reference.String(), ID: id}, SignInPending, SignedIn, SignInFailed)
}

func (r *Registry) signIn(ctx context.Context, reference Reference, method string, request any, allowed ...SignInState) (SignInStatus, error) {
	var status SignInStatus
	if err := r.requires(ctx, reference.Type, CapabilitySignIn); err != nil {
		return status, err
	}
	if err := r.call(ctx, reference.Type, method, request, &status); err != nil {
		return status, err
	}
	for _, state := range allowed {
		if status.State == state {
			return status, nil
		}
	}
	return SignInStatus{}, fmt.Errorf("%s: %s answered the state %q, not one of %v", r.clients[reference.Type].Binary().Path, method, status.State, allowed)
}

// StartSignIn begins a login for reference, for a person to finish at its URL.
func (r *Registry) StartSignIn(ctx context.Context, reference Reference) (SignIn, error) {
	var started SignIn
	if err := r.requires(ctx, reference.Type, CapabilitySignIn); err != nil {
		return started, err
	}
	if err := r.call(ctx, reference.Type, MethodSignInStart, ReferenceRequest{Ref: reference.String()}, &started); err != nil {
		return started, err
	}
	if err := started.valid(); err != nil {
		return SignIn{}, fmt.Errorf("%s: %s: %w", r.clients[reference.Type].Binary().Path, MethodSignInStart, err)
	}
	return started, nil
}

func (s SignIn) valid() error {
	if s.ID == "" {
		return fmt.Errorf("the sign-in has no id")
	}
	target, err := url.Parse(s.URL)
	if err != nil {
		return fmt.Errorf("the sign-in's URL cannot be read")
	}
	host := target.Hostname()
	loopback := host == "localhost" || net.ParseIP(host).IsLoopback()
	if host == "" || target.User != nil || target.Scheme != "https" && (target.Scheme != "http" || !loopback) {
		return fmt.Errorf("the sign-in's URL is not https, or http on this machine")
	}
	return nil
}
