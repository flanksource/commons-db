package context

import (
	"fmt"
	"time"

	"github.com/samber/lo"

	"github.com/flanksource/commons-db/types"
	"github.com/flanksource/commons/logger"
	"github.com/patrickmn/go-cache"
)

const defaultEnvCacheTTL = time.Minute

// envCache is scoped in every key by the Kubernetes API and authorization
// fingerprint. This prevents a value fetched by one cluster or principal from
// satisfying a lookup made by another.
var envCache = cache.New(defaultEnvCacheTTL, 2*defaultEnvCacheTTL)

func GetEnvValueFromCache(ctx Context, input types.EnvVar, namespace string) (value string, err error) {
	if input.IsEmpty() {
		return "", nil
	}
	timeout := envLookupTimeout(ctx, false)
	if input.ValueFrom != nil && !lo.IsEmpty(input.ValueFrom.OnePassword) {
		timeout = onePasswordTimeout(ctx)
	} else if input.ValueFrom != nil && input.ValueFrom.OIDC != nil {
		timeout = oidcTimeout(ctx)
	} else if input.ValueFrom != nil && !lo.IsEmpty(input.ValueFrom.Connection) {
		timeout = connectionTimeout(ctx)
	} else if input.ValueFrom != nil && (!lo.IsEmpty(input.ValueFrom.GitCredential) || !lo.IsEmpty(input.ValueFrom.Keychain)) {
		timeout = hostCredentialTimeout(ctx)
	}
	ctx, cancel := ctx.WithTimeout(timeout)
	defer cancel()
	if namespace == "" {
		namespace = ctx.GetNamespace()
	}
	var source = ""

	if input.ValueFrom == nil {
		source = "static"
		value = input.ValueStatic
	} else if input.ValueFrom.SecretKeyRef != nil && !input.ValueFrom.SecretKeyRef.IsEmpty() {
		source = fmt.Sprintf("secret(%s/%s).%s", namespace, input.ValueFrom.SecretKeyRef.Name, input.ValueFrom.SecretKeyRef.Key)
		value, err = GetSecretFromCache(ctx, namespace, input.ValueFrom.SecretKeyRef.Name, input.ValueFrom.SecretKeyRef.Key)
	} else if input.ValueFrom.ConfigMapKeyRef != nil && !input.ValueFrom.ConfigMapKeyRef.IsEmpty() {
		source = fmt.Sprintf("configmap(%s/%s).%s", namespace, input.ValueFrom.ConfigMapKeyRef.Name, input.ValueFrom.ConfigMapKeyRef.Key)
		value, err = GetConfigMapFromCache(ctx, namespace, input.ValueFrom.ConfigMapKeyRef.Name, input.ValueFrom.ConfigMapKeyRef.Key)
	} else if input.ValueFrom.HelmRef != nil && !input.ValueFrom.HelmRef.IsEmpty() {
		source = fmt.Sprintf("helm(%s/%s).%s", namespace, input.ValueFrom.HelmRef.Name, input.ValueFrom.HelmRef.Key)
		value, err = GetHelmValueFromCache(ctx, namespace, input.ValueFrom.HelmRef.Name, input.ValueFrom.HelmRef.Key)
	} else if !lo.IsEmpty(input.ValueFrom.ServiceAccount) {
		source = fmt.Sprintf("service-account(%s/%s)", namespace, *input.ValueFrom.ServiceAccount)
		value, err = GetServiceAccountTokenFromCache(ctx, namespace, *input.ValueFrom.ServiceAccount)
	} else if !lo.IsEmpty(input.ValueFrom.OnePassword) {
		source = fmt.Sprintf("1password(%s)", *input.ValueFrom.OnePassword)
		value, err = GetOnePasswordValueFromCache(ctx, *input.ValueFrom.OnePassword)
	} else if input.ValueFrom.OIDC != nil {
		source = describeOIDC(*input.ValueFrom.OIDC)
		value, err = GetOIDCTokenFromCache(ctx, namespace, *input.ValueFrom.OIDC)
	} else if !lo.IsEmpty(input.ValueFrom.Connection) {
		source = input.ValueFrom.String()
		value, err = GetConnectionCredentialFromCache(ctx, *input.ValueFrom.Connection)
	} else if !lo.IsEmpty(input.ValueFrom.GitCredential) {
		source = input.ValueFrom.String()
		value, err = GetGitCredentialFromCache(ctx, *input.ValueFrom.GitCredential)
	} else if !lo.IsEmpty(input.ValueFrom.Keychain) {
		source = input.ValueFrom.String()
		value, err = GetKeychainValueFromCache(ctx, *input.ValueFrom.Keychain)
	}

	if err != nil {
		ctx.Logger.V(3).Infof("lookup[%s] failed %s => %s", input.Name, source, err.Error())
	} else if ctx.Logger.IsLevelEnabled(5) {
		ctx.Logger.V(5).Infof("lookup[%s] %s => %s", input.Name, source, logger.PrintableSecret(value))
	}

	return value, err
}

func GetEnvStringFromCache(ctx Context, env string, namespace string) (string, error) {
	var envvar types.EnvVar
	if err := envvar.Scan(env); err != nil {
		return "", err
	}
	return GetEnvValueFromCache(ctx, envvar, namespace)
}

// envLookupTimeout bounds a lookup. A 1Password reference read without
// a service account waits for a person to approve the prompt; killing `op`
// before they do fails the lookup and the next one prompts again.
func envLookupTimeout(ctx Context, ambientPrompt bool) time.Duration {
	if ambientPrompt {
		return ctx.Properties().Duration("envvar.1password.lookup.timeout", 2*time.Minute)
	}
	return ctx.Properties().Duration("envvar.lookup.timeout", 5*time.Second)
}

func envCacheTTL(ctx Context, override string) time.Duration {
	base := ctx.Properties().Duration("envvar.cache.timeout", defaultEnvCacheTTL)
	if override != "" {
		return ctx.Properties().Duration(override, base)
	}
	return base
}

func (ctx Context) Lookup(namespace string) *EnvVarSourceBuilder {
	return &EnvVarSourceBuilder{
		envVarSource: &types.EnvVarSource{},
		context:      ctx,
		namespace:    namespace,
	}
}

type EnvVarSourceBuilder struct {
	envVarSource *types.EnvVarSource
	context      Context
	namespace    string
}

func (b *EnvVarSourceBuilder) MustGetString() string {
	value, err := b.GetString()
	if err != nil {
		panic(err)
	}
	return value
}

func (b *EnvVarSourceBuilder) GetString() (string, error) {

	return GetEnvValueFromCache(b.context, types.EnvVar{ValueFrom: b.envVarSource}, b.namespace)
}

func (b *EnvVarSourceBuilder) WithServiceAccount(name string) *EnvVarSourceBuilder {
	b.envVarSource.ServiceAccount = &name
	return b
}

func (b *EnvVarSourceBuilder) WithOIDC(source types.OIDCSource) *EnvVarSourceBuilder {
	b.envVarSource.OIDC = &source
	return b
}

func (b *EnvVarSourceBuilder) WithConnection(reference string) *EnvVarSourceBuilder {
	b.envVarSource.Connection = &reference
	return b
}

func (b *EnvVarSourceBuilder) WithHelmRef(name, key string) *EnvVarSourceBuilder {
	b.envVarSource.HelmRef = &types.HelmRefKeySelector{
		LocalObjectReference: types.LocalObjectReference{Name: name},
		Key:                  key,
	}
	return b
}

func (b *EnvVarSourceBuilder) WithConfigMapKeyRef(name, key string) *EnvVarSourceBuilder {
	b.envVarSource.ConfigMapKeyRef = &types.ConfigMapKeySelector{
		LocalObjectReference: types.LocalObjectReference{Name: name},
		Key:                  key,
	}
	return b
}

func (b *EnvVarSourceBuilder) WithSecretKeyRef(name, key string) *EnvVarSourceBuilder {
	b.envVarSource.SecretKeyRef = &types.SecretKeySelector{
		LocalObjectReference: types.LocalObjectReference{Name: name},
		Key:                  key,
	}
	return b
}
