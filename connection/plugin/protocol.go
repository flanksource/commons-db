// Package plugin adds connection types from executables. An executable named
// connection-<type>, found in CONNECTION_PLUGINS_DIR or on $PATH, answers
// connection://<type>/<name>[/<child>] references by speaking
// flanksource.connections/v1: newline-delimited JSON-RPC 2.0 on its stdin and
// stdout, logging to stderr and exiting when stdin closes.
//
// A host opens a Registry over what Discover finds. A program serves the
// protocol by passing a Provider to Serve.
package plugin

import (
	"encoding/json"
	"time"

	"github.com/flanksource/commons-db/connection/crd"
	"github.com/flanksource/commons-db/plugin"
)

// Protocol is the version this package speaks. Another minor version of the
// same major is compatible: either side ignores fields it does not know.
const Protocol = "flanksource.connections/v1"

// The protocol's methods.
const (
	MethodInitialize   = plugin.MethodInitialize // InitializeRequest → Info
	MethodList         = "connections/list"      // ListRequest → ListResponse
	MethodDescribe     = "connections/describe"  // ReferenceRequest → Entry
	MethodResolve      = "connections/resolve"   // ReferenceRequest → Resolved
	MethodInject       = "connections/inject"    // InjectRequest → Injection
	MethodRequest      = "credentials/request"   // CredentialRequest → Resolved
	MethodRenew        = "lease/renew"           // LeaseRequest → Lease
	MethodRelease      = "lease/release"         // LeaseRequest → {}
	MethodSignInStatus = "signin/status"         // ReferenceRequest → SignInStatus
	MethodSignInStart  = "signin/start"          // ReferenceRequest → SignIn
	MethodSignInPoll   = "signin/poll"           // SignInPollRequest → SignInStatus
	MethodSave         = "connections/save"      // with CapabilityManage
	MethodDelete       = "connections/delete"    // with CapabilityManage
)

// Capability is an optional part of the protocol a plugin serves.
type Capability string

const (
	CapabilityInject    Capability = "inject"
	CapabilityTemporary Capability = "temporary"
	CapabilityLease     Capability = "lease"
	CapabilityManage    Capability = "manage"
	CapabilitySignIn    Capability = "signin"
)

type InitializeRequest = plugin.InitializeRequest

// Info is what a plugin says of the type it adds.
type Info struct {
	Protocol string `json:"protocol"`
	// Version is the plugin's own.
	Version string `json:"version,omitempty"`
	Type    string `json:"type"`
	Label   string `json:"label,omitempty"`
	Icon    string `json:"icon,omitempty"`
	// Schema is the JSON schema of a connection's properties.
	Schema json.RawMessage `json:"schema,omitempty"`
	// Children are the connections one of this type can have beneath it.
	Children     []ChildType  `json:"children,omitempty"`
	Capabilities []Capability `json:"capabilities,omitempty"`
}

type ChildType struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Label string `json:"label,omitempty"`
}

type ListRequest struct {
	// Type keeps the connections with a child of that type; "" keeps all.
	Type string `json:"type,omitempty"`
	// Text keeps the connections whose name or label contains it.
	Text   string            `json:"text,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	// Cursor is the Next of the page before; "" is the first page.
	Cursor string `json:"cursor,omitempty"`
}

type ListResponse struct {
	Items []Entry `json:"items"`
	// Next is the cursor of the page after; "" when this is the last.
	Next string `json:"next,omitempty"`
}

// Entry is a connection as a picker shows it. It never holds a secret.
type Entry struct {
	Ref   string `json:"ref"`
	Name  string `json:"name"`
	Type  string `json:"type"`
	Label string `json:"label,omitempty"`
	// URL is the server it connects to, without a credential.
	URL        string            `json:"url,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
	Children   []Child           `json:"children,omitempty"`
	UpdatedAt  time.Time         `json:"updatedAt,omitzero"`
}

type Child struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

type ReferenceRequest struct {
	Ref string `json:"ref"`
}

// Resolved is a connection ready to use. A credential the host can read for
// itself stays a reference (secret://, op://, ...).
type Resolved struct {
	Connection crd.ConnectionSpec `json:"connection"`
	// UpdatedAt is when the connection last changed: hosts key what they cache
	// about a connection on it.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
	// Lease bounds the credential's life; nil when it has no end.
	Lease *Lease `json:"lease,omitempty"`
}

type Lease struct {
	// ID renews and releases the lease; "" when it can only expire.
	ID        string    `json:"id,omitempty"`
	ExpiresAt time.Time `json:"expiresAt"`
	Renewable bool      `json:"renewable,omitempty"`
}

type LeaseRequest struct {
	ID string `json:"id"`
}

// Mode is who holds the credential a command uses.
type Mode string

const (
	// ModeDirect gives the command the credential.
	ModeDirect Mode = "direct"
	// ModeProxied gives the command a placeholder and a proxy that swaps it. The
	// host makes both from what resolve answers, and does not ask to inject.
	ModeProxied Mode = "proxied"
)

// Target is where the command runs.
type Target string

const (
	TargetHost   Target = "host"
	TargetRunner Target = "runner"
)

type InjectRequest struct {
	Ref    string `json:"ref"`
	Mode   Mode   `json:"mode"`
	Target Target `json:"target"`
	// Cluster is the Kubernetes context of the cluster a runner is in, as this
	// host names it; "" when it is not known.
	Cluster string `json:"cluster,omitempty"`
}

// DirPlaceholder in an Injection's variable stands for the private directory
// the host writes its files to.
const DirPlaceholder = "${CONNECTION_DIR}"

// Injection is what a command needs to use a connection.
type Injection struct {
	Env map[string]string `json:"env,omitempty"`
	// Sensitive are the variables of Env that hold a credential. The host
	// redacts their values from what the command prints, and no others.
	Sensitive []string `json:"sensitive,omitempty"`
	Files     []File   `json:"files,omitempty"`
}

type File struct {
	// Path is relative to DirPlaceholder.
	Path    string `json:"path"`
	Content []byte `json:"content"`
}

// CredentialRequest asks for a new, short-lived credential.
type CredentialRequest struct {
	Ref string `json:"ref"`
	// TTLSeconds is how long the credential must last.
	TTLSeconds int64 `json:"ttlSeconds"`
	// Scope narrows what the credential may do, in the connection type's terms.
	Scope json.RawMessage `json:"scope,omitempty"`
	// Reason and Caller are for the audit trail.
	Reason string `json:"reason,omitempty"`
	Caller string `json:"caller,omitempty"`
}
