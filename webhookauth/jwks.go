package webhookauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
)

const (
	keysTTL = time.Hour
	// refetchAfter bounds how often a key id nobody published refetches the set.
	refetchAfter = 30 * time.Second
	maxKeysBytes = 1 << 20
)

// signingMethods are the asymmetric ones: a published key must never be taken
// for a shared secret.
var signingMethods = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA"}

var (
	errUnknownKey = errors.New("it is signed with a key that is not published")
	keysClient    = &http.Client{Timeout: 10 * time.Second}
)

// keySet is the keys published at url, fetched when first needed.
type keySet struct {
	url string

	mu      sync.Mutex
	keys    *jose.JSONWebKeySet
	fetched time.Time
}

func (k *keySet) verify(r *http.Request) error {
	scheme, raw, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || raw == "" {
		return unauthorized("it sent no bearer token")
	}
	var fetchErr error
	_, err := jwt.Parse(strings.TrimSpace(raw), func(token *jwt.Token) (any, error) {
		id, _ := token.Header["kid"].(string)
		key, err := k.key(r.Context(), id, token.Method.Alg())
		if err != nil && !errors.Is(err, errUnknownKey) {
			fetchErr = err
		}
		return key, err
	}, jwt.WithValidMethods(signingMethods))
	switch {
	case fetchErr != nil:
		return fetchErr
	case err != nil:
		return unauthorized("%v", err)
	}
	return nil
}

func (k *keySet) key(ctx context.Context, id, algorithm string) (any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	age := time.Since(k.fetched)
	if k.keys == nil || age >= keysTTL {
		if err := k.fetch(ctx); err != nil {
			return nil, err
		}
	}
	if key := k.published(id, algorithm); key != nil {
		return key, nil
	}
	if time.Since(k.fetched) >= refetchAfter {
		if err := k.fetch(ctx); err != nil {
			return nil, err
		}
		if key := k.published(id, algorithm); key != nil {
			return key, nil
		}
	}
	return nil, errUnknownKey
}

func (k *keySet) published(id, algorithm string) any {
	for _, key := range k.keys.Key(id) {
		if key.Valid() && key.IsPublic() && (key.Use == "" || key.Use == "sig") && (key.Algorithm == "" || key.Algorithm == algorithm) {
			return key.Key
		}
	}
	return nil
}

func (k *keySet) fetch(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return err
	}
	response, err := keysClient.Do(request)
	if err != nil {
		return fmt.Errorf("webhook authentication: fetch jwt.jwksUri: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("webhook authentication: fetch jwt.jwksUri: %s answered %s", k.url, response.Status)
	}
	var keys jose.JSONWebKeySet
	if err := json.NewDecoder(io.LimitReader(response.Body, maxKeysBytes)).Decode(&keys); err != nil {
		return fmt.Errorf("webhook authentication: %s is not a JSON web key set: %w", k.url, err)
	}
	k.keys, k.fetched = &keys, time.Now()
	return nil
}
