package inject

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

var sqlTypes = []string{models.ConnectionTypePostgres, models.ConnectionTypeMySQL, models.ConnectionTypeSQLServer, models.ConnectionTypeClickHouse}

const fieldNames = "url, username, password, certificate, properties.<name>, secrets.<name>, and for SQL host, port and database"

// mapped sets each variable of env to the field of raw it names.
func mapped(ctx dbcontext.Context, raw *models.Connection, env map[string]string) (*Result, error) {
	hydrated, err := dbcontext.HydrateConnection(ctx, clone(raw))
	if err != nil {
		return nil, err
	}
	result := &Result{Env: map[string]string{}}
	for name, path := range env {
		value, sensitive, err := Field(hydrated, path)
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", name, err)
		}
		result.Env[name] = value
		if sensitive {
			result.Sensitive = append(result.Sensitive, value)
		}
	}
	return result, nil
}

// Field is the value path names in a hydrated connection, and whether it is a
// credential. A field the connection does not set is an error.
func Field(hydrated *models.Connection, path string) (value string, sensitive bool, err error) {
	if name, ok := strings.CutPrefix(path, "secrets."); ok {
		value, err = hydrated.Secret(name)
		return value, true, err
	}
	if name, ok := strings.CutPrefix(path, "properties."); ok {
		// A property can hold a credential too, such as an HTTP bearer token.
		value, sensitive = hydrated.Properties[name], true
	} else if slices.Contains(sqlTypes, hydrated.Type) && slices.Contains([]string{"host", "port", "database", "username", "password"}, path) {
		if value, err = sqlField(hydrated, path); err != nil {
			return "", false, err
		}
		sensitive = path == "password"
	} else {
		switch path {
		case "url":
			// A URL can carry a login.
			value, sensitive = hydrated.URL, strings.Contains(hydrated.URL, "@")
		case "username":
			value = hydrated.Username
		case "password":
			value, sensitive = hydrated.Password, true
		case "certificate":
			value, sensitive = hydrated.Certificate, true
		default:
			return "", false, fmt.Errorf("%q is not a field of a %s connection (%s)", path, hydrated.Type, fieldNames)
		}
	}
	if value == "" {
		return "", false, fmt.Errorf("the connection has no %s", path)
	}
	return value, sensitive, nil
}

func sqlField(hydrated *models.Connection, path string) (string, error) {
	target, password, err := login(hydrated)
	if err != nil {
		return "", err
	}
	return map[string]string{"host": target.Host, "port": target.Port, "database": target.Database, "username": target.User, "password": password}[path], nil
}

func login(hydrated *models.Connection) (connection.SQLTarget, string, error) {
	var sql connection.SQLConnection
	if err := sql.FromModel(*hydrated); err != nil {
		return connection.SQLTarget{}, "", err
	}
	return sql.Login()
}

// sqlEnv is the variables a database's own command-line client reads.
func sqlEnv(ctx dbcontext.Context, raw *models.Connection) (*Result, error) {
	hydrated, err := dbcontext.HydrateConnection(ctx, clone(raw))
	if err != nil {
		return nil, err
	}
	target, password, err := login(hydrated)
	if err != nil {
		return nil, err
	}
	env := map[string]string{"SQLCMDSERVER": target.Host, "SQLCMDDBNAME": target.Database, "SQLCMDUSER": target.User, "SQLCMDPASSWORD": password}
	if target.Port != "" {
		env["SQLCMDSERVER"] += "," + target.Port // sqlcmd's own separator
	}
	if hydrated.Type == models.ConnectionTypePostgres {
		env = postgresEnv(hydrated, target, password)
	}
	result := &Result{Env: map[string]string{}}
	for name, value := range env {
		if value != "" {
			result.Env[name] = value
		}
	}
	if password != "" {
		result.Sensitive = append(result.Sensitive, password)
	}
	return result, nil
}

func postgresEnv(hydrated *models.Connection, target connection.SQLTarget, password string) map[string]string {
	address := url.URL{Scheme: "postgres", Host: target.Host, Path: "/" + target.Database}
	if target.Port != "" {
		address.Host += ":" + target.Port
	}
	address.User = url.User(target.User)
	if password != "" {
		address.User = url.UserPassword(target.User, password)
	}
	var sslmode string
	if given, err := url.Parse(hydrated.URL); err == nil && given.Scheme != "" {
		address.RawQuery, sslmode = given.RawQuery, given.Query().Get("sslmode")
	}
	return map[string]string{"DATABASE_URL": address.String(), "PGHOST": target.Host, "PGPORT": target.Port, "PGDATABASE": target.Database,
		"PGUSER": target.User, "PGPASSWORD": password, "PGSSLMODE": sslmode}
}
