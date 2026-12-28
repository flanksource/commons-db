package context

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/commons-db/types"
)

const (
	// oidcTokenDirsProperty has the directories, with commas between them, that a
	// token file can be in. Whoever writes a reference also chooses who gets the
	// token, so that any other file would be theirs to read.
	oidcTokenDirsProperty = "envvar.oidc.token.dirs"
	defaultOIDCTokenDirs  = "/var/run/secrets"
)

func oidcTimeout(ctx Context) time.Duration {
	return ctx.Properties().Duration("envvar.oidc.lookup.timeout", 30*time.Second)
}

func oidcTokenDirs(ctx Context) string {
	return cmp.Or(ctx.Properties().String(oidcTokenDirsProperty, defaultOIDCTokenDirs), defaultOIDCTokenDirs)
}

// GetOIDCTokenFromCache exchanges the identity of a workload for an access token,
// and keeps that until a minute before it expires.
func GetOIDCTokenFromCache(ctx Context, namespace string, source types.OIDCSource) (string, error) {
	if err := source.Validate(); err != nil {
		return "", err
	}
	id, err := oidcCacheID(ctx, namespace, source)
	if err != nil {
		return "", err
	}
	return envLookup{
		id:      id,
		timeout: oidcTimeout(ctx),
		resolve: func(ctx Context) (string, time.Time, error) {
			token, expires, err := exchangeOIDCToken(ctx, namespace, source)
			if err != nil {
				return "", time.Time{}, fmt.Errorf("%s: %w", describeOIDC(source), err)
			}
			if expires = expires.Add(-time.Minute); !time.Now().Before(expires) {
				return "", time.Time{}, fmt.Errorf("%s: the access token expires too soon", describeOIDC(source))
			}
			return token, expires, nil
		},
	}.get(ctx)
}

// InvalidateOIDCToken makes the next lookup exchange the identity again, with a
// client secret that is read again too.
func InvalidateOIDCToken(ctx Context, namespace string, source types.OIDCSource) error {
	id, err := oidcCacheID(ctx, namespace, source)
	if err != nil {
		return err
	}
	dropEnvValue(ctx, id)
	if source.Exchange != nil && source.Exchange.ClientSecretRef != nil {
		return InvalidateSecretCache(ctx, namespace, source.Exchange.ClientSecretRef.Name, source.Exchange.ClientSecretRef.Key)
	}
	return nil
}

// oidcCacheID is scoped to the cluster and namespace when something is read from
// there, and else to this process, whose identity it is.
func oidcCacheID(ctx Context, namespace string, source types.OIDCSource) (string, error) {
	scope := "host"
	if source.Identity.TokenFile() != "" {
		scope += "/" + oidcTokenDirs(ctx)
	}
	account := source.Identity.ServiceAccount
	if account != nil && account.Name != "" || source.Exchange != nil && source.Exchange.ClientSecretRef != nil {
		_, cluster, err := localKubernetesCacheScope(ctx)
		if err != nil {
			return "", err
		}
		scope += "/" + cluster + "/" + namespace
	}
	return scope + "/" + source.String(), nil
}

// describeOIDC has nothing that somebody could have put a secret in.
func describeOIDC(source types.OIDCSource) string {
	identity, _ := source.Identity.Kind()
	target, _ := source.Target()
	return strings.TrimSpace(fmt.Sprintf("oidc(%s to %s)", identity, target))
}
