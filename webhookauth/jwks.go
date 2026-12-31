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

	"github.com/flanksource/commons/logger"
	"github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
)

const (
	keysTTL = time.Hour
	// refetchAfter bounds how often a key id nobody published refetches the set.
	refetchAfter = 30 * time.Second
	// retryAfter is the pause after a fetch that failed.
	retryAfter   = 5 * time.Second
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
	keys    []jose.JSONWebKey
	fetched time.Time
	// attempted is when the last fetch ended, and failure its error.
	attempted time.Time
	failure   error
	// fetching is closed when the running fetch ends; nil when none is.
	fetching chan struct{}
}

func (k *keySet) verify(r *http.Request, auth JWT) error {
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
	}, jwt.WithValidMethods(signingMethods), jwt.WithIssuer(auth.Issuer), jwt.WithAudience(auth.Audience), jwt.WithExpirationRequired())
	switch {
	case fetchErr != nil:
		return fetchErr
	case err != nil:
		return unauthorized("%v", err)
	}
	return nil
}

// key is the published key id, waiting for a fetch only when it is not known.
func (k *keySet) key(ctx context.Context, id, algorithm string) (any, error) {
	for {
		key, fetching, err := k.lookup(id, algorithm)
		if fetching == nil {
			return key, err
		}
		select {
		case <-fetching:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// lookup is the key, why there is none, or the fetch that may bring it.
func (k *keySet) lookup(id, algorithm string) (any, <-chan struct{}, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if time.Since(k.fetched) < keysTTL {
		if key := k.published(id, algorithm); key != nil {
			return key, nil, nil
		}
	}
	pause := refetchAfter
	if k.failure != nil {
		pause = retryAfter
	}
	switch {
	case k.fetching != nil:
		return nil, k.fetching, nil
	case time.Since(k.attempted) >= pause:
		k.fetching = make(chan struct{})
		go k.refresh()
		return nil, k.fetching, nil
	case k.failure != nil:
		return nil, nil, k.failure
	}
	return nil, nil, errUnknownKey
}

func (k *keySet) published(id, algorithm string) any {
	for _, key := range k.keys {
		if key.KeyID == id && key.Valid() && key.IsPublic() && (key.Use == "" || key.Use == "sig") && (key.Algorithm == "" || key.Algorithm == algorithm) {
			return key.Key
		}
	}
	return nil
}

// refresh fetches for every request that waits, so it outlives the one that
// started it.
func (k *keySet) refresh() {
	keys, err := fetchKeys(k.url)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.attempted, k.failure = time.Now(), err
	if err == nil {
		k.keys, k.fetched = keys, k.attempted
	}
	close(k.fetching)
	k.fetching = nil
}

func fetchKeys(address string) ([]jose.JSONWebKey, error) {
	response, err := keysClient.Get(address)
	if err != nil {
		return nil, fmt.Errorf("webhook authentication: fetch jwt.jwksUri: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("webhook authentication: fetch jwt.jwksUri: %s answered %s", address, response.Status)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxKeysBytes)).Decode(&set); err != nil {
		return nil, fmt.Errorf("webhook authentication: %s is not a JSON web key set: %w", address, err)
	}
	if set.Keys == nil {
		return nil, fmt.Errorf("webhook authentication: %s is not a JSON web key set: it has no keys", address)
	}
	keys := make([]jose.JSONWebKey, 0, len(set.Keys))
	for i, entry := range set.Keys {
		var key jose.JSONWebKey
		if err := json.Unmarshal(entry, &key); err != nil {
			logger.Warnf("webhook authentication: ignore key %d of %s: %v", i, address, err)
			continue
		}
		keys = append(keys, key)
	}
	return keys, nil
}
