package connection

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// JiraConnection is a Jira Cloud site and the credentials to
// call its REST API. It authenticates in one of two shapes: basic auth
// (username = account email, password = API token) or a Bearer OAuth access
// token. A bearer connection may omit the URL, in which case the site is
// discovered from the token's accessible resources.
type JiraConnection struct {
	ConnectionName      string `json:"connection,omitempty" yaml:"connection,omitempty"`
	URL                 string `json:"url,omitempty" yaml:"url,omitempty"`
	types.HTTPBasicAuth `json:",inline" yaml:",inline"`
	// Bearer is an OAuth access token.
	Bearer types.EnvVar `json:"bearer,omitempty" yaml:"bearer,omitempty"`
	// CloudID routes requests through api.atlassian.com/ex/jira/<cloudID>,
	// which scoped API tokens and OAuth tokens require.
	CloudID string `json:"cloudID,omitempty" yaml:"cloudID,omitempty"`
}

// FromModel loads a stored jira connection: the URL, basic-auth credentials,
// the "bearer" property and the "cloudID" property.
func (c *JiraConnection) FromModel(conn models.Connection) error {
	*c = JiraConnection{}
	return c.fillFromModel(conn)
}

func (c *JiraConnection) fillFromModel(conn models.Connection) error {
	if conn.Type != models.ConnectionTypeJira {
		return fmt.Errorf("connection[%s] has type %s, expected %s", conn.Name, conn.Type, models.ConnectionTypeJira)
	}
	if c.URL == "" {
		c.URL = conn.URL
	}
	if c.CloudID == "" {
		c.CloudID = conn.Properties["cloudID"]
	}
	// Credentials are one shape or the other, so a caller that supplied either
	// keeps its own rather than being mixed with the stored one.
	if !c.HTTPBasicAuth.IsEmpty() || !c.Bearer.IsEmpty() {
		return nil
	}
	if err := c.Username.Scan(conn.Username); err != nil {
		return fmt.Errorf("error scanning username: %w", err)
	}
	if err := c.Password.Scan(conn.Password); err != nil {
		return fmt.Errorf("error scanning password: %w", err)
	}
	if bearer := conn.Properties["bearer"]; bearer != "" {
		if err := c.Bearer.Scan(bearer); err != nil {
			return fmt.Errorf("error scanning bearer: %w", err)
		}
	}
	return nil
}

// Hydrate fills fields the caller left empty from the connection named by
// ConnectionName, then resolves references for the site URL and credentials.
func (c *JiraConnection) Hydrate(ctx ConnectionContext) error {
	if c.ConnectionName != "" {
		conn, err := ctx.HydrateConnectionByURL(c.ConnectionName)
		if err != nil {
			return err
		}
		if conn == nil {
			return fmt.Errorf("connection[%s] not found", c.ConnectionName)
		}
		if err := c.fillFromModel(*conn); err != nil {
			return err
		}
	}
	var siteRef types.EnvVar
	if err := siteRef.Scan(c.URL); err != nil {
		return err
	}
	var err error
	if c.URL, err = ctx.GetEnvValueFromCache(siteRef, ctx.GetNamespace()); err != nil {
		return err
	}
	for _, value := range []*types.EnvVar{&c.Username, &c.Password, &c.Bearer} {
		if value.ValueStatic, err = ctx.GetEnvValueFromCache(*value, ctx.GetNamespace()); err != nil {
			return err
		}
	}
	return nil
}

// Validate refuses a connection that cannot make a request: it must carry
// exactly one credential shape and, unless it is a bearer connection that
// discovers its site, a valid https site. It checks what is set, so a value
// that is still a reference (secret://...) counts as set and is not inspected;
// ValidateResolved is the check before a request.
func (c JiraConnection) Validate() error {
	basic, bearer := !c.HTTPBasicAuth.IsEmpty(), !c.Bearer.IsEmpty()
	switch {
	case basic && bearer:
		return fmt.Errorf("configure either a Jira API token (username and password) or an OAuth bearer token, not both")
	case !basic && !bearer:
		return fmt.Errorf("jira credentials require an API token (username and password) or an OAuth bearer token")
	case basic && c.Username.IsEmpty():
		return fmt.Errorf("jira API token requires a username or email")
	case basic && c.Password.IsEmpty():
		return fmt.Errorf("jira username requires an API token as its password")
	case bearer && strings.IndexFunc(c.Bearer.ValueStatic, func(r rune) bool { return r <= ' ' || r >= 127 }) >= 0:
		return fmt.Errorf("jira OAuth bearer token contains invalid characters")
	case c.URL == "" && !bearer:
		return fmt.Errorf("jira site is required")
	case c.URL == "":
		return nil
	}
	var site types.EnvVar
	if err := site.Scan(c.URL); err != nil {
		return err
	}
	if site.ValueFrom != nil {
		return nil
	}
	_, err := c.Site()
	return err
}

// ValidateResolved is Validate for a hydrated connection: it also refuses a
// credential that is still an unresolved reference, which would otherwise be
// sent as an empty one.
func (c JiraConnection) ValidateResolved() error {
	for _, value := range []struct {
		name string
		env  types.EnvVar
	}{{"username", c.Username}, {"password", c.Password}, {"bearer", c.Bearer}} {
		if value.env.ValueStatic == "" && !value.env.IsEmpty() {
			return fmt.Errorf("jira %s is an unresolved reference: hydrate the connection first", value.name)
		}
	}
	return c.Validate()
}

// Site is the normalized site URL: a bare name gains .atlassian.net, the scheme
// defaults to https, and http is accepted only for a loopback host.
func (c JiraConnection) Site() (string, error) {
	site := strings.TrimSpace(c.URL)
	if site == "" {
		return "", fmt.Errorf("jira site is required")
	}
	if !strings.Contains(site, "://") {
		if !strings.Contains(site, ".") && !strings.Contains(site, ":") {
			site += ".atlassian.net"
		}
		site = "https://" + site
	}
	parsed, err := url.Parse(site)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("invalid Jira site URL")
	}
	if parsed.Scheme != "https" && (parsed.Scheme != "http" || !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, parsed.Hostname())) {
		return "", fmt.Errorf("jira site requires HTTPS")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}
