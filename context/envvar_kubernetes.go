package context

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"dario.cat/mergo"
	"github.com/ohler55/ojg/jp"
	"github.com/samber/lo"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const helmSecretType = "helm.sh/release.v1"

func GetHelmValuesFromCache(ctx Context, namespace, releaseName string) (map[string]any, error) {

	client, err := ctx.LocalKubernetes()
	if err != nil {
		return nil, fmt.Errorf("error creating kubernetes client: %w", err)
	}

	secretList, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
		FieldSelector: fmt.Sprintf("type=%s", helmSecretType),
		LabelSelector: fmt.Sprintf("status=deployed,name=%s", releaseName),
		Limit:         1,
	})
	if err != nil {
		return nil, fmt.Errorf("could not get secrets in namespace: %s: %w", namespace, err)
	}

	if len(secretList.Items) == 0 {
		return nil, fmt.Errorf("a deployed helm secret was not found %s/%s", namespace, releaseName)
	}
	secret := secretList.Items[0]

	if secret.Name == "" {
		return nil, fmt.Errorf("could not find helm secret %s/%s", namespace, releaseName)
	}

	release, err := base64.StdEncoding.DecodeString(string(secret.Data["release"]))
	if err != nil {
		return nil, fmt.Errorf("could not base64 decode helm secret %s/%s: %w", namespace, secret.Name, err)
	}

	gzipReader, err := gzip.NewReader(bytes.NewReader(release))
	if err != nil {
		return nil, fmt.Errorf("could not unzip helm secret %s/%s: %w", namespace, secret.Name, err)
	}

	var rawJson map[string]any
	if err := json.NewDecoder(gzipReader).Decode(&rawJson); err != nil {
		return nil, fmt.Errorf("could not decode unzipped helm secret %s/%s: %w", namespace, secret.Name, err)
	}

	var chartValues any = map[string]any{}
	if chart, ok := rawJson["chart"].(map[string]any); ok {
		chartValues = chart["values"]
	}
	merged := make(map[string]any)
	if config := rawJson["config"]; config != nil {
		var ok bool
		merged, ok = config.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expected Helm config object for secret %s/%s, got %T", namespace, secret.Name, config)
		}
	}

	if err := mergo.Merge(&merged, chartValues); err != nil {
		return nil, fmt.Errorf("could not merge helm config and values of helm secret %s/%s: %w", namespace, secret.Name, err)
	}
	return merged, nil
}
func GetHelmValueFromCache(ctx Context, namespace, releaseName, key string) (string, error) {
	_, scope, err := localKubernetesCacheScope(ctx)
	if err != nil {
		return "", err
	}
	return envLookup{
		id:  fmt.Sprintf("%s/helm/%s/%s/%s", scope, namespace, releaseName, key),
		ttl: envCacheTTL(ctx, "envvar.helm.cache.timeout"),
		resolve: func(ctx Context) (string, time.Time, error) {
			merged, err := GetHelmValuesFromCache(ctx, namespace, releaseName)
			if err != nil {
				return "", time.Time{}, err
			}
			keyJPExpr, err := jp.ParseString(key)
			if err != nil {
				return "", time.Time{}, fmt.Errorf("could not parse key:%s. must be a valid jsonpath expression. %w", key, err)
			}
			results := keyJPExpr.Get(merged)
			if len(results) == 0 {
				return "", time.Time{}, fmt.Errorf("could not find key %s in merged helm secret %s/%s", key, namespace, lo.Keys(merged))
			}
			val := ""
			if len(results) == 1 {
				switch v := results[0].(type) {
				case string:
					val = v
				case []byte:
					val = string(v)
				case int, int32, int64:
					val = fmt.Sprintf("%d", v)
				case float32, float64:
					val = fmt.Sprintf("%0f", v)
				default:
					b, err := json.Marshal(v)
					if err != nil {
						return "", time.Time{}, fmt.Errorf("could not marshal merged helm secret %s/%s: %w", namespace, releaseName, err)
					}
					val = string(b)
				}
			}
			return val, time.Time{}, nil
		},
	}.get(ctx)
}

func GetSecretFromCache(ctx Context, namespace, name, key string) (string, error) {
	client, scope, err := localKubernetesCacheScope(ctx)
	if err != nil {
		return "", err
	}
	return envLookup{
		id:  secretCacheID(scope, namespace, name, key),
		ttl: envCacheTTL(ctx, "envvar.cache.timeout"),
		resolve: func(ctx Context) (string, time.Time, error) {
			secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return "", time.Time{}, fmt.Errorf("could not find secret %s/%s: %w", namespace, name, err)
			}
			if secret == nil {
				return "", time.Time{}, fmt.Errorf("could not get contents of secret %s/%s", namespace, name)
			}
			resolved, ok := secret.Data[key]
			if !ok {
				return "", time.Time{}, fmt.Errorf("could not find key %v in secret %s/%s (%s)", key, namespace, name, strings.Join(lo.Keys(secret.Data), ", "))
			}
			return string(resolved), time.Time{}, nil
		},
	}.get(ctx)
}

func secretCacheID(scope, namespace, name, key string) string {
	return fmt.Sprintf("%s/secret/%s/%s/%s", scope, namespace, name, key)
}

func configMapCacheID(scope, namespace, name, key string) string {
	return fmt.Sprintf("%s/cm/%s/%s/%s", scope, namespace, name, key)
}

func GetConfigMapFromCache(ctx Context, namespace, name, key string) (string, error) {
	client, scope, err := localKubernetesCacheScope(ctx)
	if err != nil {
		return "", err
	}
	return envLookup{
		id:  configMapCacheID(scope, namespace, name, key),
		ttl: envCacheTTL(ctx, "envvar.cache.timeout"),
		resolve: func(ctx Context) (string, time.Time, error) {
			configMap, err := client.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return "", time.Time{}, fmt.Errorf("could not get configmap %s/%s: %w", namespace, name, err)
			}
			if configMap == nil {
				return "", time.Time{}, fmt.Errorf("could not get contents of configmap %s/%s", namespace, name)
			}
			resolved, ok := configMap.Data[key]
			if !ok {
				return "", time.Time{}, fmt.Errorf("could not find key %v in configmap %s/%s (%s)", key, namespace, name,
					strings.Join(lo.Keys(configMap.Data), ", "))
			}
			return resolved, time.Time{}, nil
		},
	}.get(ctx)
}

func GetServiceAccountTokenFromCache(ctx Context, namespace, serviceAccount string) (string, error) {
	_, scope, err := localKubernetesCacheScope(ctx)
	if err != nil {
		return "", err
	}
	return envLookup{
		id: fmt.Sprintf("%s/sa-token/%s/%s", scope, namespace, serviceAccount),
		resolve: func(ctx Context) (string, time.Time, error) {
			return requestServiceAccountToken(ctx, serviceAccountTokenRequest{Namespace: namespace, Name: serviceAccount})
		},
	}.get(ctx)
}

// serviceAccountTokenRequest is for the API server when it has no audiences.
type serviceAccountTokenRequest struct {
	Namespace, Name string
	Audiences       []string
}

// requestServiceAccountToken returns a token, and when to stop using it: a minute
// before it expires.
func requestServiceAccountToken(ctx Context, request serviceAccountTokenRequest) (string, time.Time, error) {
	client, err := ctx.LocalKubernetes()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("error creating kubernetes client: %w", err)
	}
	tokenRequest, err := client.CoreV1().ServiceAccounts(request.Namespace).CreateToken(ctx, request.Name,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: request.Audiences}}, metav1.CreateOptions{})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("could not get token for service account %s/%s: %w", request.Namespace, request.Name, err)
	}
	expires := tokenRequest.Status.ExpirationTimestamp.Add(-time.Minute)
	if !time.Now().Before(expires) {
		return "", time.Time{}, fmt.Errorf("service account token for %s/%s expires too soon", request.Namespace, request.Name)
	}
	return tokenRequest.Status.Token, expires, nil
}

// InvalidateSecretCache and InvalidateConfigMapCache provide an explicit hook
// for controllers that observe Kubernetes resource-version changes.
func InvalidateSecretCache(ctx Context, namespace, name, key string) error {
	_, scope, err := localKubernetesCacheScope(ctx)
	if err != nil {
		return err
	}
	dropEnvValue(ctx, secretCacheID(scope, namespace, name, key))
	return nil
}

func InvalidateConfigMapCache(ctx Context, namespace, name, key string) error {
	_, scope, err := localKubernetesCacheScope(ctx)
	if err != nil {
		return err
	}
	dropEnvValue(ctx, configMapCacheID(scope, namespace, name, key))
	return nil
}

// InvalidateConnectionSecrets drops every cached env value the connection
// resolves through, so an explicit re-check reads a rotated secret instead of
// serving the last one for the remainder of the cache TTL. Connection edits do
// not touch the referenced Secret or ConfigMap, so nothing else invalidates
// these entries.
func InvalidateConnectionSecrets(ctx Context, connection *models.Connection) error {
	if connection == nil {
		return nil
	}
	var err error
	ctx, err = ctx.WithConnectionKubernetes(connection)
	if err != nil {
		return err
	}
	namespace := connection.Namespace
	if namespace == "" {
		namespace = ctx.GetNamespace()
	}

	values := []string{connection.URL, connection.Username, connection.Password, connection.Certificate}
	for name, value := range connection.Properties {
		if name != NestedConnectionProperty && name != HeadersProperty {
			values = append(values, value)
		}
	}
	for _, secret := range connection.Secrets {
		values = append(values, secret.String())
	}
	headers, err := ConnectionHeaders(connection)
	if err != nil {
		return fmt.Errorf("connection %q: %w", connection.Name, err)
	}
	for _, header := range headers {
		values = append(values, header.String())
	}
	for _, value := range values {
		var envvar types.EnvVar
		if err := envvar.Scan(value); err != nil || envvar.ValueFrom == nil {
			continue
		}
		var err error
		switch {
		case envvar.ValueFrom.SecretKeyRef != nil && !envvar.ValueFrom.SecretKeyRef.IsEmpty():
			err = InvalidateSecretCache(ctx, namespace, envvar.ValueFrom.SecretKeyRef.Name, envvar.ValueFrom.SecretKeyRef.Key)
		case envvar.ValueFrom.ConfigMapKeyRef != nil && !envvar.ValueFrom.ConfigMapKeyRef.IsEmpty():
			err = InvalidateConfigMapCache(ctx, namespace, envvar.ValueFrom.ConfigMapKeyRef.Name, envvar.ValueFrom.ConfigMapKeyRef.Key)
		case envvar.ValueFrom.OIDC != nil:
			err = InvalidateOIDCToken(ctx, namespace, *envvar.ValueFrom.OIDC)
		case !lo.IsEmpty(envvar.ValueFrom.Connection):
			err = InvalidateConnectionCredential(ctx, *envvar.ValueFrom.Connection)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
