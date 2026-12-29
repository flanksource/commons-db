package plugin

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/flanksource/clicky/jsonrpc"

	"github.com/flanksource/commons-db/plugin"
)

// Provider is a connection type a program serves. Injector, Minter, Leaser and
// SignIner are the optional parts: implementing one declares its capability.
type Provider interface {
	// Info describes the type; Serve fills in Protocol and Capabilities.
	Info() Info
	// List must not return a secret.
	List(ctx context.Context, request ListRequest) (ListResponse, error)
	Describe(ctx context.Context, reference Reference) (Entry, error)
	Resolve(ctx context.Context, reference Reference) (Resolved, error)
}

type Injector interface {
	Inject(ctx context.Context, reference Reference, request InjectRequest) (Injection, error)
}

type Minter interface {
	Request(ctx context.Context, reference Reference, request CredentialRequest) (Resolved, error)
}

type Leaser interface {
	Renew(ctx context.Context, id string) (Lease, error)
	Release(ctx context.Context, id string) error
}

// Serve answers a host on this process's stdin and stdout until stdin closes.
// See plugin.Serve for what becomes of os.Stdout.
func Serve(ctx context.Context, provider Provider) error {
	return plugin.Serve(ctx, func(plugin.Notify) jsonrpc.Handler { return NewHandler(provider) })
}

// NewHandler answers the protocol's methods with provider.
func NewHandler(provider Provider) jsonrpc.Handler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		result, err := handle(ctx, provider, method, params)
		return result, plugin.ToRPC(err)
	}
}

func handle(ctx context.Context, provider Provider, method string, params json.RawMessage) (any, error) {
	switch method {
	case MethodInitialize:
		return describe(provider), nil
	case MethodList:
		return plugin.With(params, func(request ListRequest) (any, error) { return provider.List(ctx, request) })
	case MethodDescribe:
		return plugin.With(params, func(request ReferenceRequest) (any, error) {
			return referring(provider, request.Ref, func(reference Reference) (any, error) { return provider.Describe(ctx, reference) })
		})
	case MethodResolve:
		return plugin.With(params, func(request ReferenceRequest) (any, error) {
			return referring(provider, request.Ref, func(reference Reference) (any, error) { return provider.Resolve(ctx, reference) })
		})
	}
	return handleOptional(ctx, provider, method, params)
}

func handleOptional(ctx context.Context, provider Provider, method string, params json.RawMessage) (any, error) {
	injector, injects := provider.(Injector)
	minter, mints := provider.(Minter)
	leaser, leases := provider.(Leaser)
	signIner, signsIn := provider.(SignIner)
	switch {
	case method == MethodInject && injects:
		return plugin.With(params, func(request InjectRequest) (any, error) {
			return referring(provider, request.Ref, func(reference Reference) (any, error) { return injector.Inject(ctx, reference, request) })
		})
	case method == MethodRequest && mints:
		return plugin.With(params, func(request CredentialRequest) (any, error) {
			return referring(provider, request.Ref, func(reference Reference) (any, error) { return minter.Request(ctx, reference, request) })
		})
	case slices.Contains([]string{MethodSignInStatus, MethodSignInStart, MethodSignInPoll}, method) && signsIn:
		return handleSignIn(ctx, provider, signIner, method, params)
	case method == MethodRenew && leases:
		return plugin.With(params, func(request LeaseRequest) (any, error) { return leaser.Renew(ctx, request.ID) })
	case method == MethodRelease && leases:
		return plugin.With(params, func(request LeaseRequest) (any, error) { return struct{}{}, leaser.Release(ctx, request.ID) })
	}
	return nil, Refuse(ReasonUnsupported, "%s connections do not support %s", provider.Info().Type, method)
}

func describe(provider Provider) Info {
	info := provider.Info()
	info.Protocol, info.Capabilities = Protocol, nil
	if _, ok := provider.(Injector); ok {
		info.Capabilities = append(info.Capabilities, CapabilityInject)
	}
	if _, ok := provider.(Minter); ok {
		info.Capabilities = append(info.Capabilities, CapabilityTemporary)
	}
	if _, ok := provider.(Leaser); ok {
		info.Capabilities = append(info.Capabilities, CapabilityLease)
	}
	if _, ok := provider.(SignIner); ok {
		info.Capabilities = append(info.Capabilities, CapabilitySignIn)
	}
	return info
}

func referring(provider Provider, ref string, answer func(Reference) (any, error)) (any, error) {
	reference, ok := ParseReference(ref)
	if typ := provider.Info().Type; !ok || reference.Type != typ {
		return nil, Refuse(ReasonNotFound, "%q is not a connection://%s/<name>[/<child>] reference", ref, typ)
	}
	return answer(reference)
}
