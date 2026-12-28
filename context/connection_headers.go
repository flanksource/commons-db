package context

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// HeadersProperty has the headers that an HTTP connection sends with every
// request, as a JSON list of types.EnvVar.
const HeadersProperty = "headers"

// ConnectionHeaders are the headers of an HTTP connection, whose values are
// references until HydrateConnection. Other types have none: an SMTP connection
// uses the property for something else.
func ConnectionHeaders(connection *models.Connection) ([]types.EnvVar, error) {
	property := connection.Properties[HeadersProperty]
	if property == "" || !isHTTPConnection(connection.Type) {
		return nil, nil
	}
	var headers []types.EnvVar
	if err := json.Unmarshal([]byte(property), &headers); err != nil {
		// Neither the property nor err, which may quote it, is shown.
		return nil, errors.New("properties.headers is not a JSON list of {name, value or valueFrom}")
	}
	return headers, nil
}

// hydrateHeaders writes the headers back with their values. It comes after the
// templates, which must not see what is in a value.
func hydrateHeaders(ctx Context, connection *models.Connection) error {
	headers, err := ConnectionHeaders(connection)
	if err != nil {
		return fmt.Errorf("connection %q: %w", connection.Name, err)
	}
	if len(headers) == 0 {
		return nil
	}
	for i, header := range headers {
		value, err := GetEnvValueFromCache(ctx, header, connection.Namespace)
		if err != nil {
			return fmt.Errorf("connection %q header %q: %w", connection.Name, header.Name, err)
		}
		headers[i] = types.EnvVar{Name: header.Name, ValueStatic: value}
	}
	encoded, err := json.Marshal(headers)
	if err != nil {
		return err
	}
	connection.Properties[HeadersProperty] = string(encoded)
	return nil
}
