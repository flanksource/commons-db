// Package spiffe gets the identity of a workload from the SPIFFE Workload API, such
// as that of a SPIRE agent.
package spiffe

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

// SocketEnv names the Workload API when no socket is given.
const SocketEnv = "SPIFFE_ENDPOINT_SOCKET"

// TokenOptions say which token to ask for.
type TokenOptions struct {
	// Socket is such as unix:///run/spire/agent.sock.
	Socket   string
	Audience string
	// ID picks one of the workload's SPIFFE IDs. Without it the token is of the default one.
	ID string
}

// Token gets a JWT-SVID, which is an OIDC token when the trust domain has an OIDC
// discovery provider.
func Token(ctx context.Context, options TokenOptions) (string, error) {
	if options.Audience == "" {
		return "", errors.New("spiffe: a JWT-SVID needs an audience")
	}
	params := jwtsvid.Params{Audience: options.Audience}
	if options.ID != "" {
		id, err := spiffeid.FromString(options.ID)
		if err != nil {
			return "", fmt.Errorf("spiffe: invalid ID %q: %w", options.ID, err)
		}
		params.Subject = id
	}
	var client []workloadapi.ClientOption
	if options.Socket != "" {
		client = append(client, workloadapi.WithAddr(options.Socket))
	} else if os.Getenv(SocketEnv) == "" {
		return "", fmt.Errorf("spiffe: want a socket of the Workload API, or %s", SocketEnv)
	}
	svid, err := workloadapi.FetchJWTSVID(ctx, params, client...)
	if err != nil {
		return "", fmt.Errorf("spiffe: getting a JWT-SVID: %w", err)
	}
	return svid.Marshal(), nil
}
