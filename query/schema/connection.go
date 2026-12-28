// The connection form's JSON schema: a component per connection type, bundled into the schema
// clicky-ui renders, narrowed to the types and value sources a host allows.
package schema

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/flanksource/clicky/rpc"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/observability"
	"github.com/flanksource/commons-db/types"
)

// baseConnectionForm is the minimal field set every connection shares: name and
// namespace plus the generic properties map. The discriminator `type` is added
// separately (its enum is dynamic). The per-type fields (url, credentials,
// certificate, ...) live on the provider structs (connection_providers.go) so a
// connection only shows the fields it uses. The order= tags drive the render
// order (emitted as x-clicky-order, sorted by clicky-ui).
type baseConnectionForm struct {
	Name       string              `json:"name"       clicky:"title=Name,order=0,required"`
	Namespace  string              `json:"namespace"  clicky:"type=k8s-namespace-selector,title=Namespace,order=1"`
	Properties types.JSONStringMap `json:"properties" clicky:"title=Properties,order=7"`
}

// allConnectionTypes is the full set of connection types, kept in sync with the
// models constants so the `type` enum never drifts. A subset (the backends with
// a query provider) get a tailored if/then branch via tailoredProviders; the
// rest fall back to the generic base fields.
var allConnectionTypes = []string{
	models.ConnectionTypeAnthropic, models.ConnectionTypeAWS, models.ConnectionTypeAWSKMS,
	models.ConnectionTypeAzure, models.ConnectionTypeAzureDevops, models.ConnectionTypeAzureKeyVault,
	models.ConnectionTypeClickHouse, models.ConnectionTypeDiscord, models.ConnectionTypeDynatrace,
	models.ConnectionTypeElasticSearch, models.ConnectionTypeEmail, models.ConnectionTypeFolder,
	models.ConnectionTypeGCP, models.ConnectionTypeGCPKMS, models.ConnectionTypeGCS,
	models.ConnectionTypeGemini, models.ConnectionTypeGenericWebhook, models.ConnectionTypeGit,
	models.ConnectionTypeGithub, models.ConnectionTypeGitlab, models.ConnectionTypeGoogleChat,
	models.ConnectionTypeHTTP, models.ConnectionTypeIFTTT, models.ConnectionTypeJaeger, models.ConnectionTypeJira,
	models.ConnectionTypeJMeter, models.ConnectionTypeKubernetes, models.ConnectionTypeLDAP,
	models.ConnectionTypeLoki,
	models.ConnectionTypeMatrix, models.ConnectionTypeMattermost, models.ConnectionTypeMongo,
	models.ConnectionTypeMySQL, models.ConnectionTypeNtfy, models.ConnectionTypeOllama,
	models.ConnectionTypeOpenAI, models.ConnectionTypeOpenTelemetry, models.ConnectionTypeOpenSearch, models.ConnectionTypeOpsGenie,
	models.ConnectionTypePostgres, models.ConnectionTypePrometheus, models.ConnectionTypePushbullet,
	models.ConnectionTypePushover, models.ConnectionTypeRedis, models.ConnectionTypeRestic,
	models.ConnectionTypeRocketchat, models.ConnectionTypeS3, models.ConnectionTypeSFTP,
	models.ConnectionTypeSlack, models.ConnectionTypeSlackWebhook, models.ConnectionTypeSMB, models.ConnectionTypeSQLite,
	models.ConnectionTypeSQLServer, models.ConnectionTypeTeams, models.ConnectionTypeTelegram,
	models.ConnectionTypeWebhook, models.ConnectionTypeWindows, models.ConnectionTypeZulipChat,
}

func connectionTypeEnum() []string { return allConnectionTypes }

// connectionTypeIcons maps each connection type to a runtime icon name (resolved
// by clicky-ui's fallback icon provider, e.g. @flanksource/icons), so the type
// picker renders as an icon grid (x-enum-icons). Names mirror flanksource-ui's
// connectionTypes.tsx. Kept in sync with allConnectionTypes by the drift-guard test.
var connectionTypeIcons = map[string]string{
	models.ConnectionTypeAnthropic:      "anthropic",
	models.ConnectionTypeAWS:            "aws",
	models.ConnectionTypeAWSKMS:         "aws-kms",
	models.ConnectionTypeAzure:          "azure",
	models.ConnectionTypeAzureDevops:    "azure-devops",
	models.ConnectionTypeAzureKeyVault:  "azure-key-vault",
	models.ConnectionTypeClickHouse:     "clickhouse",
	models.ConnectionTypeDiscord:        "discord",
	models.ConnectionTypeDynatrace:      "dynatrace",
	models.ConnectionTypeElasticSearch:  "elasticsearch",
	models.ConnectionTypeEmail:          "email",
	models.ConnectionTypeFolder:         "folder",
	models.ConnectionTypeGCP:            "google-cloud",
	models.ConnectionTypeGCPKMS:         "gcp-kms",
	models.ConnectionTypeGCS:            "gcp-cloud-storage",
	models.ConnectionTypeGemini:         "gemini",
	models.ConnectionTypeGenericWebhook: "webhook",
	models.ConnectionTypeGit:            "git",
	models.ConnectionTypeGithub:         "github",
	models.ConnectionTypeGitlab:         "gitlab",
	models.ConnectionTypeGoogleChat:     "google-chat",
	models.ConnectionTypeHTTP:           "http",
	models.ConnectionTypeIFTTT:          "ifttt",
	models.ConnectionTypeJaeger:         "jaeger",
	models.ConnectionTypeJira:           "jira",
	models.ConnectionTypeJMeter:         "jmeter",
	models.ConnectionTypeKubernetes:     "k8s",
	models.ConnectionTypeLDAP:           "ldap",
	models.ConnectionTypeLoki:           "grafana",
	models.ConnectionTypeMatrix:         "matrix",
	models.ConnectionTypeMattermost:     "mattermost",
	models.ConnectionTypeMongo:          "mongo",
	models.ConnectionTypeMySQL:          "mysql",
	models.ConnectionTypeNtfy:           "ntfy",
	models.ConnectionTypeOllama:         "ollama",
	models.ConnectionTypeOpenAI:         "openai",
	models.ConnectionTypeOpenTelemetry:  "opentelemetry",
	models.ConnectionTypeOpenSearch:     "opensearch",
	models.ConnectionTypeOpsGenie:       "opsgenie",
	models.ConnectionTypePostgres:       "postgres",
	models.ConnectionTypePrometheus:     "prometheus",
	models.ConnectionTypePushbullet:     "pushbullet",
	models.ConnectionTypePushover:       "pushover",
	models.ConnectionTypeRedis:          "redis",
	models.ConnectionTypeRestic:         "restic",
	models.ConnectionTypeRocketchat:     "rocket",
	models.ConnectionTypeS3:             "aws-s3",
	models.ConnectionTypeSFTP:           "sftp",
	models.ConnectionTypeSlack:          "slack",
	models.ConnectionTypeSlackWebhook:   "slack",
	models.ConnectionTypeSMB:            "smb",
	models.ConnectionTypeSQLite:         "database",
	models.ConnectionTypeSQLServer:      "sqlserver",
	models.ConnectionTypeTeams:          "teams",
	models.ConnectionTypeTelegram:       "telegram",
	models.ConnectionTypeWebhook:        "webhook",
	models.ConnectionTypeWindows:        "windows",
	models.ConnectionTypeZulipChat:      "zulip",
}

// ConnectionTypeIcon returns the runtime icon name for a connection type, or ""
// for an unknown one, so a listing wears the mark the type picker offers.
func ConnectionTypeIcon(connectionType string) string {
	return connectionTypeIcons[connectionType]
}

// ConnectionSource returns the externally referenced connection schema graph.
// Bundle converts it to the self-contained document returned by Connection.
func ConnectionSource() Schema {
	flat := reflectStruct(baseConnectionForm{})
	props := Schema{}
	for name, raw := range flat["properties"].(map[string]any) {
		props[name] = Schema(raw.(map[string]any))
	}
	props["type"] = Schema{
		"type":           "string",
		"title":          "Type",
		"enum":           connectionTypeEnum(),
		"x-enum-icons":   connectionTypeIcons,
		"x-enum-display": "combobox",
	}

	var allOf []any
	for _, typ := range allConnectionTypes {
		allOf = append(allOf, Schema{
			"if": Schema{
				"properties": Schema{"type": Schema{"const": typ}},
				"required":   []string{"type"},
			},
			"then": Schema{"$ref": "connections/" + typ + ".json"},
		})
	}

	return Schema{
		"$schema":         Draft,
		"title":           "Connection",
		"type":            "object",
		"required":        []string{"name", "type"},
		"properties":      props,
		"x-discriminator": "type",
		"allOf":           allOf,
	}
}

// ConnectionComponents returns a standalone form schema for every known
// connection type. Types without tailored fields still receive the base form.
func ConnectionComponents() map[string]Schema { return connectionComponents(true) }

// connectionComponents is ConnectionComponents, each type's form offering a
// Kubernetes cluster to read its values from when kubernetes is set; the
// kubernetes type's form always offers its own cluster.
func connectionComponents(kubernetes bool) map[string]Schema {
	components := make(map[string]Schema, len(allConnectionTypes))
	for _, typ := range allConnectionTypes {
		flat := reflectStruct(baseConnectionForm{})
		props := Schema{}
		for name, raw := range flat["properties"].(map[string]any) {
			props[name] = Schema(raw.(map[string]any))
		}
		props["type"] = Schema{"type": "string", "title": "Type", "const": typ}
		props["logging"] = connectionLoggingSchema(typ)
		required := []string{"name", "type"}
		var addressOptions any
		var authentication Schema
		if cfg, ok := tailoredProviders[typ]; ok {
			branch := tailoredBranch(typ, cfg)["then"].(Schema)
			addressOptions = branch["anyOf"]
			for name, raw := range branch["properties"].(Schema) {
				props[name] = raw
			}
			required = appendUnique(required, stringSlice(branch["required"])...)
		}
		if typ == models.ConnectionTypeGithub {
			authentication = githubAuthentication(props)
		}
		if kubernetes || typ == "kubernetes" {
			addKubernetesSelection(props)
		}
		props["name"].(Schema)["minLength"] = 1
		components[typ] = Schema{
			"$schema":    Draft,
			"$id":        typ + ".json",
			"title":      "Connection: " + typ,
			"type":       "object",
			"required":   required,
			"properties": props,
		}
		if addressOptions != nil {
			components[typ]["anyOf"] = addressOptions
		}
		if authentication != nil {
			components[typ]["allOf"] = []any{authentication}
		}
		if typ == "kubernetes" {
			components[typ]["not"] = Schema{"description": "Choose either a kubeconfig file or a kubeconfig value, not both.", "required": []string{"certificate", "properties"}, "properties": Schema{
				"certificate": Schema{"minLength": 1},
				"properties":  Schema{"required": []string{"kubeconfig"}, "properties": Schema{"kubeconfig": Schema{"minLength": 1}}},
			}}
		}
	}
	return components
}

func connectionLoggingSchema(connectionType string) Schema {
	return Schema{
		"type":                 "object",
		"title":                "Logging",
		"description":          "Choose which sanitized connection activity is emitted at each log level.",
		"x-clicky-order":       8,
		"x-clicky-component":   "connection-logging-policy",
		"x-clicky-logging":     observability.CapabilityFor(connectionType),
		"additionalProperties": false,
	}
}

// ConnectionOptions narrows the connection form to an app's policy. An empty
// field leaves that part of the form as it is.
type ConnectionOptions struct {
	// AllowedTypes are the connection types the form offers; each must be one
	// of ConnectionTypes.
	AllowedTypes []string
	// SecretSources and URLSources are the value sources (clicky-ui's
	// SecretValueSource: secret, configmap, helm, serviceaccount, onepassword,
	// oidc, connection, value) the form's credential and URL pickers offer, advertised as the
	// root x-clicky-secret-sources and x-clicky-url-sources hints.
	SecretSources []string
	URLSources    []string
}

// clusterSources are the value sources read from a Kubernetes cluster, or that can
// be, as oidc is with the identity of a service account.
var clusterSources = []string{"secret", "configmap", "helm", "serviceaccount", "oidc"}

// ReadsKubernetes is whether a value may come from a Kubernetes cluster, so a
// connection may select the cluster: an empty source list allows any source.
func (o ConnectionOptions) ReadsKubernetes() bool {
	for _, sources := range [][]string{o.SecretSources, o.URLSources} {
		if len(sources) == 0 || slices.ContainsFunc(sources, func(source string) bool { return slices.Contains(clusterSources, source) }) {
			return true
		}
	}
	return false
}

// ConnectionTypes are the connection types the form knows.
func ConnectionTypes() []string { return slices.Clone(allConnectionTypes) }

// Connection returns the bundled schema consumed by clicky-ui, narrowed to
// options. It panics on a type it does not know: callers validate a policy
// before they serve it.
func Connection(options ConnectionOptions) Schema {
	source := ConnectionSource()
	if len(options.AllowedTypes) > 0 {
		restrictConnectionTypes(source, options.AllowedTypes)
	}
	if len(options.SecretSources) > 0 {
		source["x-clicky-secret-sources"] = slices.Clone(options.SecretSources)
	}
	if len(options.URLSources) > 0 {
		source["x-clicky-url-sources"] = slices.Clone(options.URLSources)
	}
	refs := SchemaRefs("connections", connectionComponents(options.ReadsKubernetes()))
	bundled, err := Bundle(source, refs)
	if err != nil {
		panic(fmt.Sprintf("bundle connection schema: %v", err))
	}
	seedAllowedSources(bundled, map[string][]string{"k8s-secret-selector": options.SecretSources, "k8s-url-selector": options.URLSources})
	return bundled
}

// seedAllowedSources replaces a picker's x-clicky-default-source the policy
// does not allow with the first source it does, so an empty field starts on an
// allowed source rather than one the server will refuse on save. allowed maps
// a picker's x-clicky-component to its sources; an empty list allows any.
func seedAllowedSources(node any, allowed map[string][]string) {
	switch n := node.(type) {
	case map[string]any:
		component, _ := n["x-clicky-component"].(string)
		if source, ok := n["x-clicky-default-source"].(string); ok && len(allowed[component]) > 0 && !slices.Contains(allowed[component], source) {
			n["x-clicky-default-source"] = allowed[component][0]
		}
		for _, child := range n {
			seedAllowedSources(child, allowed)
		}
	case []any:
		for _, child := range n {
			seedAllowedSources(child, allowed)
		}
	}
}

// restrictConnectionTypes keeps only allowed in source's type enum, icons and
// per-type branches; Bundle then drops the components no branch references.
func restrictConnectionTypes(source Schema, allowed []string) {
	for _, typ := range allowed {
		if !slices.Contains(allConnectionTypes, typ) {
			panic(fmt.Sprintf("connection schema: unknown connection type %q", typ))
		}
	}
	enum := slices.DeleteFunc(slices.Clone(allConnectionTypes), func(typ string) bool { return !slices.Contains(allowed, typ) })
	field := source["properties"].(Schema)["type"].(Schema)
	field["enum"] = enum
	icons := map[string]string{}
	for _, typ := range enum {
		icons[typ] = connectionTypeIcons[typ]
	}
	field["x-enum-icons"] = icons
	source["allOf"] = slices.DeleteFunc(source["allOf"].([]any), func(branch any) bool {
		condition := branch.(Schema)["if"].(Schema)["properties"].(Schema)["type"].(Schema)
		return !slices.Contains(enum, condition["const"].(string))
	})
}

// SchemaRefs keys component schemas by their relative external-ref path.
func SchemaRefs(dir string, components map[string]Schema) map[string]Schema {
	refs := make(map[string]Schema, len(components))
	for name, component := range components {
		refs[dir+"/"+name+".json"] = component
	}
	return refs
}

func appendUnique(base []string, values ...string) []string {
	seen := make(map[string]bool)
	for _, value := range base {
		seen[value] = true
	}
	for _, value := range values {
		if !seen[value] {
			base = append(base, value)
			seen[value] = true
		}
	}
	return base
}

// tailoredBranch builds one `{if: type==X, then: {...}}` conditional by reflecting
// a provider struct: top-level fields land in `then.properties`, `property=`-tagged
// fields nest under the `properties` object (the connection's Properties map).
func tailoredBranch(typ string, cfg any) Schema {
	flat := reflectStruct(cfg)
	if typ == models.ConnectionTypeSQLite {
		flat["properties"].(map[string]any)["url"].(map[string]any)["x-local-file"] = "sqlite"
	}

	props := Schema{}
	propProps := Schema{}
	propertyRequired := []string{}
	required := stringSlice(flat["required"])
	for name, raw := range flat["properties"].(map[string]any) {
		fs := Schema(raw.(map[string]any))
		if key, ok := fs["x-clicky-property"].(string); ok {
			delete(fs, "x-clicky-property")
			if typ == "opentelemetry" && key == "connection" {
				fs["x-clicky-lookup"] = Schema{
					"url": "/api/v1/connection", "filter": "connection", "searchParam": "__lookup_q", "multi": false,
					"scope": Schema{"param": "types", "from": "type", "map": map[string][]string{"opentelemetry": {"opensearch"}}},
				}
			}
			propProps[key] = fs
			if slices.Contains(required, name) {
				propertyRequired = append(propertyRequired, key)
				required = slices.DeleteFunc(required, func(value string) bool { return value == name })
			}
			continue
		}
		props[name] = fs
	}

	if len(propProps) > 0 && !isHTTPConnectionType(typ) {
		properties := Schema{"type": "object", "title": "Properties", "properties": propProps}
		if typ == models.ConnectionTypeEmail {
			props["url"].(Schema)["pattern"] = `^smtp://(\[[0-9a-fA-F:]+\]|[^:/@?#\s]+):[1-9][0-9]{0,4}/?$`
			properties["title"] = "Mail delivery"
			properties["x-clicky-order"] = 6
			properties["x-columns"] = 2
			properties["x-column-min-width"] = "16rem"
			propProps["auth"].(Schema)["enum"] = []string{"None", "Plain", "OAuth2"}
			propProps["encryption"].(Schema)["enum"] = []string{"Auto", "ExplicitTLS", "ImplicitTLS", "None"}
			propProps["encryption"].(Schema)["default"] = "Auto"
			propProps["to"].(Schema)["x-col-span"] = "full"
		}
		if typ == models.ConnectionTypeClickHouse {
			customizeClickHousePropertiesSchema(properties)
		}
		if typ == models.ConnectionTypeOpenTelemetry {
			customizeOpenTelemetryPropertiesSchema(properties)
		}
		if len(propertyRequired) > 0 {
			properties["required"] = propertyRequired
			required = append(required, "properties")
		}
		props["properties"] = properties
	}
	if isHTTPConnectionType(typ) {
		properties := httpAuthenticationSchema()
		for name, property := range propProps {
			properties["properties"].(Schema)[name] = property
		}
		if len(propertyRequired) > 0 {
			properties["required"] = appendUnique(stringSlice(properties["required"]), propertyRequired...)
			required = slices.DeleteFunc(required, func(value string) bool {
				return slices.Contains(propertyRequired, value)
			})
			required = appendUnique(required, "properties")
		}
		if typ == models.ConnectionTypeOpenSearch || typ == models.ConnectionTypeElasticSearch {
			customizeOpenSearchPropertiesSchema(properties)
		}
		props["properties"] = properties
	}

	then := Schema{}
	if len(props) > 0 {
		then["properties"] = props
	}
	if len(required) > 0 {
		then["required"] = required
	}
	if slices.Contains([]string{models.ConnectionTypePostgres, models.ConnectionTypeMySQL, models.ConnectionTypeSQLServer, models.ConnectionTypeClickHouse}, typ) {
		// Host, port and database are stored in Properties but are an alternative
		// to the URL, so the form lifts them up to render directly under it.
		address := props["properties"].(Schema)["properties"].(Schema)
		for name, order := range map[string]float64{"host": 2.1, "port": 2.2, "database": 2.3} {
			address[name].(Schema)["x-clicky-hoist"] = true
			address[name].(Schema)["x-clicky-order"] = order
		}
		then["anyOf"] = []any{
			Schema{"required": []string{"url"}, "properties": Schema{"url": Schema{"type": "string", "minLength": 1}}},
			Schema{"required": []string{"properties"}, "properties": Schema{"properties": Schema{
				"required": []string{"host", "database"}, "properties": Schema{
					"host": Schema{"type": "string", "minLength": 1}, "database": Schema{"type": "string", "minLength": 1},
				},
			}}},
		}
	}

	return Schema{
		"if": Schema{
			"properties": Schema{"type": Schema{"const": typ}},
			"required":   []string{"type"},
		},
		"then": then,
	}
}

func customizeOpenSearchPropertiesSchema(properties Schema) {
	// The saved connection's inspected targets (wildcard groups, indexes, aliases,
	// data streams); a typed wildcard is offered with the indexes it covers.
	index := properties["properties"].(Schema)["index"].(Schema)
	index["description"] = "Index, alias, data stream or wildcard pattern (such as logs-*) queried when a profile names none."
	index["x-clicky-lookup"] = Schema{
		"url": "/api/v1/connection", "filter": "index", "searchParam": "__lookup_q", "multi": false,
		"scope": Schema{"param": "id", "from": "id"},
	}
	threshold := properties["properties"].(Schema)["paging_threshold"].(Schema)
	threshold["description"] = "Requested row threshold for normal page/limit paging (0–10000). Larger or unbounded reads use the paging mode. Zero always uses the paging mode."
	threshold["default"] = "10000"
	threshold["pattern"] = "^(0|[1-9][0-9]{0,3}|10000)$"
	field := properties["properties"].(Schema)[models.OpenSearchPropertyPagingMode].(Schema)
	field["description"] = "Backend cursor used for complete reads and cursor paging."
	field["enum"] = []string{models.OpenSearchPagingModeScroll, models.OpenSearchPagingModePIT}
	field["default"] = models.OpenSearchPagingModeScroll
	field["x-enum-display"] = "segmented"
	field["x-enum-labels"] = map[string]string{
		models.OpenSearchPagingModeScroll: "Scroll",
		models.OpenSearchPagingModePIT:    "Point in time",
	}
}

func customizeOpenTelemetryPropertiesSchema(properties Schema) {
	field := properties["properties"].(Schema)["format"].(Schema)
	field["description"] = "How span documents are shaped: flat OpenTelemetry fields, or Jaeger's span documents."
	field["enum"] = []string{"flat", "jaeger"}
	field["x-enum-display"] = "segmented"
	field["x-enum-labels"] = map[string]string{"flat": "Flat", "jaeger": "Jaeger"}
	// Spans live in the referenced OpenSearch connection, so that is the one
	// inspected — even while this connection is unsaved.
	index := properties["properties"].(Schema)["index"].(Schema)
	index["x-clicky-lookup"] = Schema{
		"url": "/api/v1/connection", "filter": "index", "searchParam": "__lookup_q", "multi": false,
		"scope": Schema{"param": "connection", "from": "properties.connection"},
	}
}

func customizeClickHousePropertiesSchema(properties Schema) {
	properties["title"] = "Query limits"
	properties["description"] = "Applied to every query opened through this connection. Missing values use these safe defaults."
	properties["x-clicky-order"] = 7
	properties["x-columns"] = 2
	properties["x-column-min-width"] = "16rem"

	fields := properties["properties"].(Schema)
	numeric := map[string]struct {
		defaultValue string
		suffix       string
		unitKind     string
	}{
		models.ClickHousePropertyMaxExecutionTime: {models.ClickHouseDefaultMaxExecutionTime, "seconds", ""},
		models.ClickHousePropertyMaxRowsToRead:    {models.ClickHouseDefaultMaxRowsToRead, "rows", "count"},
		models.ClickHousePropertyMaxBytesToRead:   {models.ClickHouseDefaultMaxBytesToRead, "", "bytes"},
		models.ClickHousePropertyMaxMemoryUsage:   {models.ClickHouseDefaultMaxMemoryUsage, "", "bytes"},
		models.ClickHousePropertyMaxThreads:       {models.ClickHouseDefaultMaxThreads, "threads", ""},
	}
	for key, metadata := range numeric {
		field := fields[key].(Schema)
		field["default"] = metadata.defaultValue
		field["pattern"] = "^[1-9][0-9]*$"
		if metadata.suffix != "" {
			field["x-input-suffix"] = metadata.suffix
		}
		if metadata.unitKind != "" {
			field["x-clicky-unit"] = metadata.unitKind
		}
	}
	for key, defaultValue := range map[string]string{
		models.ClickHousePropertyReadOverflowMode:    models.ClickHouseDefaultReadOverflowMode,
		models.ClickHousePropertyTimeoutOverflowMode: models.ClickHouseDefaultTimeoutOverflowMode,
	} {
		field := fields[key].(Schema)
		field["default"] = defaultValue
		field["enum"] = []string{"throw", "break"}
		field["x-enum-display"] = "segmented"
		field["x-enum-labels"] = map[string]string{"throw": "Throw", "break": "Break"}
	}
}

func isHTTPConnectionType(typ string) bool {
	switch typ {
	case "http", "opensearch", "elasticsearch", "prometheus", "loki", "jaeger":
		return true
	default:
		return false
	}
}

// httpAuthenticationSchema stores the selected mode and its credentials in the
// connection Properties map. Keeping the discriminator inside this object lets
// JsonSchemaForm evaluate ordinary nested allOf/if/then clauses while the Go
// model continues to persist the values in its existing JSON column.
func httpAuthenticationSchema() Schema {
	secret := func(title string, order int, source string) Schema {
		field := Schema{
			"type":               "string",
			"title":              title,
			"format":             "password",
			"x-clicky-component": "k8s-secret-selector",
			"x-clicky-order":     order,
		}
		if source != "" {
			field["x-clicky-default-source"] = source
		}
		return field
	}

	authType := Schema{
		"type":           "string",
		"title":          "Authentication",
		"enum":           []string{"none", "basic", "oauth", "mtls"},
		"default":        "none",
		"x-enum-display": "segmented",
		"x-enum-labels":  map[string]string{"none": "None", "basic": "Basic", "oauth": "OAuth", "mtls": "mTLS"},
		"x-clicky-order": 0,
	}

	condition := func(authType string, properties Schema, required ...string) Schema {
		then := Schema{"properties": properties}
		if len(required) > 0 {
			then["required"] = required
		}
		return Schema{
			"if": Schema{
				"properties": Schema{"authType": Schema{"const": authType}},
				"required":   []string{"authType"},
			},
			"then": then,
		}
	}

	return Schema{
		"type":           "object",
		"title":          "Authentication",
		"x-clicky-order": 4,
		"properties":     Schema{"authType": authType},
		"required":       []string{"authType"},
		"allOf": []any{
			condition("basic", Schema{
				"username": secret("Username", 1, "value"),
				"password": secret("Password", 2, "secret"),
			}, "username", "password"),
			condition("oauth", Schema{
				"clientID":     secret("Client ID", 1, "value"),
				"clientSecret": secret("Client Secret", 2, "secret"),
				"tokenURL":     Schema{"type": "string", "title": "Token URL", "x-clicky-order": 3},
				"scopes":       Schema{"type": "string", "title": "Scopes", "description": "Comma-separated OAuth scopes", "x-clicky-order": 4},
			}, "clientID", "clientSecret", "tokenURL"),
			condition("mtls", Schema{
				"ca":   secret("CA Certificate", 1, "secret"),
				"cert": secret("Client Certificate", 2, "secret"),
				"key":  secret("Client Private Key", 3, "secret"),
			}, "cert", "key"),
		},
	}
}

// reflectStruct reflects a provider struct into a Schema map via clicky, honoring
// the clicky:"..." widget tags and the EnvVar SchemaDescriber.
func reflectStruct(cfg any) Schema {
	b, err := json.Marshal(rpc.SchemaForStruct(cfg))
	if err != nil {
		panic(fmt.Sprintf("reflect connection provider %T: %v", cfg, err))
	}
	var m Schema
	if err := json.Unmarshal(b, &m); err != nil {
		panic(fmt.Sprintf("decode connection provider %T: %v", cfg, err))
	}
	return m
}

// stringSlice converts a reflected JSON []any of strings to []string.
func stringSlice(v any) []string {
	if values, ok := v.([]string); ok {
		return values
	}
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, len(raw))
	for i, e := range raw {
		out[i] = e.(string)
	}
	return out
}
