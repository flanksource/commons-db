package context

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"

	"github.com/flanksource/commons-db/pkg/allowlist"
)

var onePasswordID = regexp.MustCompile(`^[a-z0-9]{26}$`)

// onePasswordIDAlphabet is every byte onePasswordID admits.
const onePasswordIDAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

type OnePasswordVault struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type OnePasswordItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type OnePasswordField struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Reference string `json:"reference"`
	Section   string `json:"section,omitempty"`
}

// onePasswordCatalog is the client that lists as the service account, nil for
// the `op` CLI. A context's reader reads references and lists nothing: falling
// back to another identity would show what the reader cannot read.
func onePasswordCatalog(ctx Context) (onePasswordClient, string, error) {
	if ctx.onePasswordReader() != nil {
		return nil, "", fmt.Errorf("this context's 1password reader cannot list vaults or items")
	}
	token := onePasswordToken(ctx)
	if token == "" {
		return nil, "", nil
	}
	return onePassword, token, nil
}

func ListOnePasswordVaults(ctx Context) ([]OnePasswordVault, error) {
	client, token, err := onePasswordCatalog(ctx)
	if err != nil {
		return nil, err
	}
	var vaults []OnePasswordVault
	if client != nil {
		vaults, err = client.vaults(ctx, token)
	} else {
		vaults, err = commandOnePasswordVaults(ctx, token)
	}
	if err != nil {
		return nil, err
	}
	for _, vault := range vaults {
		if err := validateOnePasswordCatalogEntry("vault", vault.ID, vault.Name); err != nil {
			return nil, err
		}
	}
	sort.Slice(vaults, func(i, j int) bool {
		if vaults[i].Name == vaults[j].Name {
			return vaults[i].ID < vaults[j].ID
		}
		return vaults[i].Name < vaults[j].Name
	})
	return vaults, nil
}

func ListOnePasswordItems(ctx Context, vaultID string) ([]OnePasswordItem, error) {
	vault, err := validateOnePasswordID("vault", vaultID)
	if err != nil {
		return nil, err
	}
	client, token, err := onePasswordCatalog(ctx)
	if err != nil {
		return nil, err
	}
	var records []OnePasswordItem
	if client != nil {
		records, err = client.items(ctx, token, vault)
	} else {
		records, err = commandOnePasswordItems(ctx, token, vault)
	}
	if err != nil {
		return nil, err
	}
	items := make([]OnePasswordItem, 0, len(records))
	for _, record := range records {
		if record.Name == "" {
			continue
		}
		if err := validateOnePasswordCatalogEntry("item", record.ID, record.Name); err != nil {
			return nil, err
		}
		items = append(items, record)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Name == items[j].Name {
			return items[i].ID < items[j].ID
		}
		return items[i].Name < items[j].Name
	})
	return items, nil
}

func ListOnePasswordFields(ctx Context, vaultID, itemID string) ([]OnePasswordField, error) {
	vault, err := validateOnePasswordID("vault", vaultID)
	if err != nil {
		return nil, err
	}
	item, err := validateOnePasswordID("item", itemID)
	if err != nil {
		return nil, err
	}
	client, token, err := onePasswordCatalog(ctx)
	if err != nil {
		return nil, err
	}
	var records []OnePasswordField
	if client != nil {
		records, err = client.fields(ctx, token, vault, item)
	} else {
		records, err = commandOnePasswordFields(ctx, token, vault, item)
	}
	if err != nil {
		return nil, err
	}
	fields := make([]OnePasswordField, 0, len(records))
	for _, field := range records {
		if field.Reference == "" {
			continue
		}
		if field.ID == "" || field.Label == "" {
			return nil, fmt.Errorf("invalid 1password field metadata: id and label are required")
		}
		if field.Reference, err = validateOnePasswordReference(field.Reference); err != nil {
			return nil, fmt.Errorf("invalid 1password field %q reference: %w", field.ID, err)
		}
		fields = append(fields, field)
	}
	sort.Slice(fields, func(i, j int) bool {
		if fields[i].Section != fields[j].Section {
			return fields[i].Section < fields[j].Section
		}
		if fields[i].Label == fields[j].Label {
			return fields[i].ID < fields[j].ID
		}
		return fields[i].Label < fields[j].Label
	})
	return fields, nil
}

func commandOnePasswordVaults(ctx Context, token string) ([]OnePasswordVault, error) {
	payload, err := onePasswordCommandFunc(ctx, token, "vault", "list", "--format=json")
	if err != nil {
		return nil, fmt.Errorf("list 1password vaults: %w", err)
	}
	var vaults []OnePasswordVault
	if err := json.Unmarshal(payload, &vaults); err != nil {
		return nil, fmt.Errorf("decode 1password vault metadata: %w", err)
	}
	return vaults, nil
}

func commandOnePasswordItems(ctx Context, token, vault string) ([]OnePasswordItem, error) {
	payload, err := onePasswordCommandFunc(ctx, token, "item", "list", "--vault", vault, "--format=json")
	if err != nil {
		return nil, fmt.Errorf("list 1password items in vault %q: %w", vault, err)
	}
	var records []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(payload, &records); err != nil {
		return nil, fmt.Errorf("decode 1password item metadata: %w", err)
	}
	items := make([]OnePasswordItem, len(records))
	for i, record := range records {
		items[i] = OnePasswordItem{ID: record.ID, Name: record.Title}
	}
	return items, nil
}

func commandOnePasswordFields(ctx Context, token, vault, item string) ([]OnePasswordField, error) {
	payload, err := onePasswordCommandFunc(ctx, token, "item", "get", item, "--vault", vault, "--format=json")
	if err != nil {
		return nil, fmt.Errorf("get 1password item %q: %w", item, err)
	}
	var record struct {
		Fields []struct {
			ID        string `json:"id"`
			Label     string `json:"label"`
			Reference string `json:"reference"`
			Section   *struct {
				Label string `json:"label"`
			} `json:"section"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(payload, &record); err != nil {
		return nil, fmt.Errorf("decode 1password field metadata: %w", err)
	}
	fields := make([]OnePasswordField, len(record.Fields))
	for i, field := range record.Fields {
		fields[i] = OnePasswordField{ID: field.ID, Label: field.Label, Reference: field.Reference}
		if field.Section != nil {
			fields[i].Section = field.Section.Label
		}
	}
	return fields, nil
}

// validateOnePasswordID checks id and returns the ID to actually use, copied out
// of onePasswordIDAlphabet. Returning the value rather than only an error keeps
// a caller from validating one string and passing a different one to the CLI.
func validateOnePasswordID(kind, id string) (string, error) {
	checked, ok := allowlist.Copy(id, onePasswordIDAlphabet)
	if !ok || !onePasswordID.MatchString(checked) {
		return "", fmt.Errorf("invalid 1password %s ID %q", kind, id)
	}
	return checked, nil
}

func validateOnePasswordCatalogEntry(kind, id, name string) error {
	if _, err := validateOnePasswordID(kind, id); err != nil {
		return err
	}
	if name == "" {
		return fmt.Errorf("invalid 1password %s metadata: name is required", kind)
	}
	return nil
}
