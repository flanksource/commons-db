package context

import (
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/commons-db/models"
)

// ErrWebAssembly is what a WebAssembly build answers where it would need a
// cluster, a process or the template engine, none of which it has.
var ErrWebAssembly = errors.New("not available in a WebAssembly build")

// onePassword is nil: only a context's OnePasswordReader reads 1Password.
var onePassword onePasswordClient

func runOnePasswordCommand(Context, string, ...string) ([]byte, error) {
	return nil, fmt.Errorf("read 1password without a reader: %w: attach one with WithOnePasswordReader", ErrWebAssembly)
}

func (k Context) wrapKubernetes(wrapped Context) Context { return wrapped }

func (k Context) WithConnectionKubernetes(connection *models.Connection) (Context, error) {
	for _, property := range []string{KubeconfigProperty, KubeContextProperty} {
		if strings.TrimSpace(connection.Properties[property]) != "" {
			return k, fmt.Errorf("connection %q: %s: %w", connection.Name, property, ErrWebAssembly)
		}
	}
	return k, nil
}

func unavailableReference(kind, namespace, name string) (string, error) {
	return "", fmt.Errorf("read %s %s/%s: %w", kind, namespace, name, ErrWebAssembly)
}

func GetSecretFromCache(_ Context, namespace, name, _ string) (string, error) {
	return unavailableReference("secret", namespace, name)
}

func GetConfigMapFromCache(_ Context, namespace, name, _ string) (string, error) {
	return unavailableReference("configmap", namespace, name)
}

func GetHelmValueFromCache(_ Context, namespace, name, _ string) (string, error) {
	return unavailableReference("helm release", namespace, name)
}

func GetServiceAccountTokenFromCache(_ Context, namespace, name string) (string, error) {
	return unavailableReference("token of service account", namespace, name)
}

// expandServiceURL refuses the URLs a cluster client would expand.
func (k Context) expandServiceURL(raw, _, _ string) (string, error) {
	scheme, _, _ := strings.Cut(raw, "://")
	switch strings.ToLower(scheme) {
	case "svc", "ip", "proxy", "host", "portforward":
		return "", fmt.Errorf("%s:// url: %w", strings.ToLower(scheme), ErrWebAssembly)
	}
	return raw, nil
}

// ResolveConnectionURL resolves a literal/EnvVar URL.
func (k Context) ResolveConnectionURL(raw, connType, namespace string) (string, error) {
	resolved, err := GetEnvStringFromCache(k, raw, namespace)
	if err != nil {
		return "", err
	}
	return k.expandServiceURL(strings.TrimSpace(resolved), connType, namespace)
}

// templateConnection refuses the fields the template engine would render,
// rather than using a URL whose $(password) is still a placeholder.
func templateConnection(connection *models.Connection, _ map[string]any) error {
	templated := func(value string) bool { return strings.Contains(value, "{{") || strings.Contains(value, "$(") }
	if templated(connection.URL) {
		return fmt.Errorf("connection %q: a template in its url: %w", connection.Name, ErrWebAssembly)
	}
	for name, value := range connection.Properties {
		if templated(value) {
			return fmt.Errorf("connection %q: a template in its property %s: %w", connection.Name, name, ErrWebAssembly)
		}
	}
	return nil
}
