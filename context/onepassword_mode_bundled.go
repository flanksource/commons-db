//go:build !wasm && onepassword_bundled && !onepassword_sideload

package context

import (
	gocontext "context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	onepassword "github.com/1password/onepassword-sdk-go"
)

// onePasswordSessionsShareCore: the SDK runs one instance of the core for every
// account, behind a lock that no caller can give up waiting for.
const onePasswordSessionsShareCore = true

// loadOnePasswordCore loads the core that 1Password's Go SDK embeds.
func loadOnePasswordCore() (onePasswordSignIn, error) {
	// Checking a reference is the SDK's one call that loads the core and needs no token.
	if err := onepassword.Secrets.ValidateSecretReference(gocontext.Background(), "op://vault/item/field"); err != nil {
		return nil, fmt.Errorf("load the bundled 1password core: %w", err)
	}
	return func(ctx gocontext.Context, token string) (onePasswordSession, error) {
		client, err := onepassword.NewClient(ctx, onepassword.WithServiceAccountToken(token),
			onepassword.WithIntegrationInfo(onePasswordIntegration, onePasswordIntegrationVersion))
		if err != nil {
			return nil, err
		}
		return bundledOnePassword{client}, nil
	}, nil
}

type bundledOnePassword struct{ client *onepassword.Client }

func (s bundledOnePassword) resolve(ctx gocontext.Context, reference string) (string, error) {
	value, err := s.client.Secrets().Resolve(ctx, reference)
	return value, bundledOnePasswordError(err)
}

func (s bundledOnePassword) vaults(ctx gocontext.Context) ([]OnePasswordVault, error) {
	listed, err := s.client.Vaults().List(ctx)
	vaults := make([]OnePasswordVault, len(listed))
	for i, vault := range listed {
		vaults[i] = OnePasswordVault{ID: vault.ID, Name: vault.Title}
	}
	return vaults, bundledOnePasswordError(err)
}

func (s bundledOnePassword) items(ctx gocontext.Context, vault string) ([]OnePasswordItem, error) {
	listed, err := s.client.Items().List(ctx, vault)
	items := make([]OnePasswordItem, len(listed))
	for i, item := range listed {
		items[i] = OnePasswordItem{ID: item.ID, Name: item.Title}
	}
	return items, bundledOnePasswordError(err)
}

func (s bundledOnePassword) item(ctx gocontext.Context, vault, item string) (record onePasswordCoreItem, err error) {
	found, err := s.client.Items().Get(ctx, vault, item)
	if err != nil {
		return record, bundledOnePasswordError(err)
	}
	metadata, err := json.Marshal(struct {
		Fields   any `json:"fields"`
		Sections any `json:"sections"`
	}{found.Fields, found.Sections})
	if err != nil {
		return record, errors.New("describe the 1password item")
	}
	return record, json.Unmarshal(metadata, &record)
}

func bundledOnePasswordError(err error) error {
	var expired *onepassword.AuthExpiredError
	if err != nil && (errors.As(err, &expired) || strings.Contains(err.Error(), "wasm stack trace")) {
		return fmt.Errorf("%w: %w", err, errOnePasswordSession)
	}
	return err
}
