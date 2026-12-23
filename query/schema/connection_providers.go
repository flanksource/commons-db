package schema

import (
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

// Provider config structs describe the connection form per backend. Field types
// and clicky:"..." tags select the widget: an EnvVar field renders as a string
// (its value round-trips as secret://name/key or a literal); `type=` picks the
// k8s secret/URL picker; `property=` routes the field into the connection's
// Properties map instead of a top-level column; `order=` sets the render order.
// Only name/namespace/properties are universal (the base form); everything else
// lives here, so a connection only shows the fields it uses. Connection types
// without an entry in tailoredProviders fall back to the base fields.

// secretCreds is the shared username/password pair rendered with the secret picker.
type secretCreds struct {
	Username types.EnvVar `json:"username" clicky:"type=k8s-secret-selector,title=Username,source=value,order=4"`
	Password types.EnvVar `json:"password" clicky:"type=k8s-secret-selector,title=Password,format=password,source=value,order=5"`
}

// httpConnection contains the transport fields shared by HTTP-family backends.
// Authentication is added as a conditional nested schema by tailoredBranch so
// the form can switch between None, Basic, OAuth and mTLS without showing every
// credential field at once.
type httpConnection struct {
	URL         types.EnvVar `json:"url"          clicky:"type=k8s-url-selector,title=URL,source=value,required,order=2,desc=Base URL of the HTTP endpoint"`
	InsecureTLS bool         `json:"insecure_tls" clicky:"title=Insecure TLS,order=3"`
}

// HTTPProvider models a generic HTTP endpoint.
type HTTPProvider struct{ httpConnection }

// OpenSearchProvider extends the HTTP form for an OpenSearch endpoint.
type OpenSearchProvider struct {
	httpConnection
	Index           string `json:"index" clicky:"property=index,title=Default index,order=4"`
	SpanLayout      string `json:"span_layout" clicky:"property=span_layout,title=Span layout overrides,format=textarea,order=7"`
	PagingMode      string `json:"paging_mode" clicky:"property=paging_mode,title=Paging mode,order=5"`
	PagingThreshold string `json:"paging_threshold" clicky:"property=paging_threshold,title=Paging threshold,order=6"`
}

// OpenTelemetryProvider delegates trace storage to a nested OpenSearch
// connection while retaining its own first-class connection identity.
type OpenTelemetryProvider struct {
	Index      string `json:"index" clicky:"property=index,title=Default index,order=3"`
	Format     string `json:"format" clicky:"property=format,title=Document format,order=4"`
	SpanLayout string `json:"span_layout" clicky:"property=span_layout,title=Span layout overrides,format=textarea,order=5"`
	Connection string `json:"connection" clicky:"property=connection,title=OpenSearch Connection,required,order=2"`
}

// PrometheusProvider extends the HTTP form for a Prometheus endpoint.
type PrometheusProvider struct{ httpConnection }

// LokiProvider extends the HTTP form for a Loki endpoint.
type LokiProvider struct{ httpConnection }

// JaegerProvider extends the HTTP form for a Jaeger query endpoint.
type JaegerProvider struct{ httpConnection }

// PostgresProvider models a postgres SQL DSN connection.
type PostgresProvider struct {
	sqlAddress
}

// MySQLProvider models a MySQL DSN connection.
type MySQLProvider struct {
	sqlAddress
}

type SQLiteProvider struct {
	URL types.EnvVar `json:"url" clicky:"type=k8s-url-selector,title=Database path,source=value,required,order=2,desc=file:/data/example.db?mode=ro"`
}

// SQLServerProvider models a SQL Server DSN connection.
type SQLServerProvider struct {
	sqlAddress
}

type sqlAddress struct {
	URL types.EnvVar `json:"url" clicky:"type=k8s-url-selector,title=Database URL,source=value,order=2,desc=Provide a database URL or fill in Host and Database below. A URL takes precedence when supplied."`
	secretCreds
	Host     string `json:"host" clicky:"property=host,title=Host,order=0,desc=Database hostname or IP address (without a scheme)"`
	Port     string `json:"port" clicky:"property=port,title=Port,order=1,desc=Optional TCP port; uses the driver default when empty"`
	Database string `json:"database" clicky:"property=database,title=Database,order=2"`
}

// ClickHouseProvider models a ClickHouse DSN connection.
type ClickHouseProvider struct {
	sqlAddress
	MaxExecutionTime    string `json:"max_execution_time"    clicky:"property=max_execution_time,title=Maximum execution time,order=0,desc=Server-side query execution limit in seconds"`
	MaxRowsToRead       string `json:"max_rows_to_read"       clicky:"property=max_rows_to_read,title=Maximum rows to read,order=1,desc=Maximum source rows a query may scan"`
	MaxBytesToRead      string `json:"max_bytes_to_read"      clicky:"property=max_bytes_to_read,title=Maximum bytes to read,order=2,desc=Maximum uncompressed source bytes a query may scan"`
	MaxMemoryUsage      string `json:"max_memory_usage"      clicky:"property=max_memory_usage,title=Maximum memory usage,order=3,desc=Maximum memory in bytes for one query"`
	MaxThreads          string `json:"max_threads"           clicky:"property=max_threads,title=Maximum threads,order=4,desc=Maximum worker threads available to one query"`
	ReadOverflowMode    string `json:"read_overflow_mode"    clicky:"property=read_overflow_mode,title=Read overflow,order=5,desc=Action when a row or byte read limit is exceeded"`
	TimeoutOverflowMode string `json:"timeout_overflow_mode" clicky:"property=timeout_overflow_mode,title=Timeout overflow,order=6,desc=Action when the execution time limit is exceeded"`
}

// RedisProvider models a Redis/Valkey endpoint. A URL may carry the database
// number and credentials; explicit username/password fields override URI auth
// after hydration when the browser creates its client.
type RedisProvider struct {
	URL types.EnvVar `json:"url" clicky:"type=k8s-url-selector,title=URL,source=value,required,order=2,desc=redis://host:6379/0"`
	secretCreds
}

// KubernetesProvider models a Kubernetes cluster connection: an optional
// kubeconfig (in-cluster config is used when empty).
type KubernetesProvider struct {
	Certificate  types.EnvVar `json:"certificate" clicky:"type=k8s-secret-selector,title=Kubeconfig,source=secret,order=6,desc=Leave empty to use the ambient cluster ($KUBECONFIG or the in-cluster service account)"`
	MaxResources int          `json:"max_resources" clicky:"property=max_resources,title=Maximum resources,order=7,desc=Maximum matching workloads read by one query (default 20)"`
	Namespace    string       `json:"namespace" clicky:"property=namespace,title=Restrict to namespace,order=8,desc=The logs view reads only this namespace and offers no namespace picker; leave empty to choose any namespace"`
}

// GCPProvider models a Google Cloud connection: optional endpoint + the required
// service account JSON. Every GCP client is scoped to a project, so the
// connection carries one rather than making each query repeat it.
type GCPProvider struct {
	URL         types.EnvVar `json:"url"         clicky:"type=k8s-url-selector,title=Endpoint,source=value,order=2"`
	Certificate types.EnvVar `json:"certificate" clicky:"type=k8s-secret-selector,title=Service Account JSON,source=secret,required,order=6"`
	Project     string       `json:"project"     clicky:"property=project,title=Project,order=7,desc=Default project for queries on this connection"`
}

// AWSProvider models an AWS connection: static credentials plus the region and
// optional role the SDK needs. Leaving the keys empty falls back to the ambient
// credential chain, or to the named shared-config profile.
type AWSProvider struct {
	URL         types.EnvVar `json:"url"          clicky:"type=k8s-url-selector,title=Endpoint,source=value,order=2,desc=Overrides the region's AWS endpoint"`
	InsecureTLS bool         `json:"insecure_tls" clicky:"title=Insecure TLS,order=3"`
	AccessKey   types.EnvVar `json:"username"     clicky:"type=k8s-secret-selector,title=Access Key ID,source=value,order=4"`
	SecretKey   types.EnvVar `json:"password"     clicky:"type=k8s-secret-selector,title=Secret Access Key,format=password,source=secret,order=5"`
	Region      string       `json:"region"       clicky:"property=region,title=Region,order=7"`
	AssumeRole  string       `json:"assumeRole"   clicky:"property=assumeRole,title=Assume Role ARN,order=8"`
	Profile     string       `json:"profile"      clicky:"property=profile,title=Profile,order=9,desc=Shared-config profile in ~/.aws/config used when no access key is set"`
}

// AzureProvider models an Azure service-principal connection.
type AzureProvider struct {
	ClientID     types.EnvVar `json:"username" clicky:"type=k8s-secret-selector,title=Client ID,source=value,required,order=4"`
	ClientSecret types.EnvVar `json:"password" clicky:"type=k8s-secret-selector,title=Client Secret,format=password,source=secret,required,order=5"`
	TenantID     string       `json:"tenant"   clicky:"property=tenant,title=Tenant ID,required,order=7"`
}

// GCSProvider models a Google Cloud Storage connection.
type GCSProvider struct {
	URL         types.EnvVar `json:"url"         clicky:"type=k8s-url-selector,title=Endpoint,source=value,order=2"`
	Certificate types.EnvVar `json:"certificate" clicky:"type=k8s-secret-selector,title=Service Account JSON,source=secret,required,order=6"`
}

// GCPKMSProvider models a Google Cloud KMS connection.
type GCPKMSProvider struct {
	URL         types.EnvVar `json:"url"         clicky:"type=k8s-url-selector,title=Endpoint,source=value,order=2"`
	Certificate types.EnvVar `json:"certificate" clicky:"type=k8s-secret-selector,title=Service Account JSON,source=secret,required,order=6"`
}

// GitProvider models a Git repository connection: URL + basic-auth, or an SSH
// private key.
type GitProvider struct {
	URL types.EnvVar `json:"url" clicky:"type=k8s-url-selector,title=URL,source=value,required,order=2"`
	secretCreds
	Certificate types.EnvVar `json:"certificate" clicky:"type=k8s-secret-selector,title=SSH Private Key,source=secret,order=6"`
}

// GithubProvider targets GitHub.com by default or a GitHub Enterprise API URL.
type GithubProvider struct {
	URL types.EnvVar `json:"url" clicky:"title=API URL,order=2,desc=Defaults to https://api.github.com"`
}

// GitlabProvider uses a token against a GitLab instance.
type GitlabProvider struct {
	URL      types.EnvVar `json:"url" clicky:"title=Instance URL,required,order=2"`
	Password types.EnvVar `json:"password" clicky:"type=k8s-secret-selector,title=Access Token,format=password,source=secret,required,order=5"`
}

// AzureDevopsProvider uses a personal access token against an organization.
type AzureDevopsProvider struct {
	URL      types.EnvVar `json:"url" clicky:"title=Organization URL,required,order=2"`
	Password types.EnvVar `json:"password" clicky:"type=k8s-secret-selector,title=Personal Access Token,format=password,source=secret,required,order=5"`
}

type EmailProvider struct {
	URL         string       `json:"url" clicky:"title=SMTP server URL,required,order=2,desc=Include the port as in smtp://mail.example.org:587"`
	Username    types.EnvVar `json:"username" clicky:"type=k8s-secret-selector,title=SMTP username,source=value,order=4"`
	Password    types.EnvVar `json:"password" clicky:"type=k8s-secret-selector,title=Password or access token,format=password,source=value,order=5"`
	FromAddress string       `json:"fromAddress" clicky:"property=fromAddress,title=From address,format=email,required,order=1"`
	FromName    string       `json:"fromName" clicky:"property=fromName,title=Sender name,order=2"`
	Auth        string       `json:"auth" clicky:"property=auth,title=Authentication,order=3,desc=Defaults to Plain with credentials and None without them"`
	Encryption  string       `json:"encryption" clicky:"property=encryption,title=Encryption,order=4,desc=Auto uses STARTTLS. Use ImplicitTLS for port 465."`
	To          string       `json:"to" clicky:"property=to,title=Default recipients,order=5,desc=Comma-separated addresses for messages without recipients"`
}

// JiraProvider models a Jira site with one of two credentials: an API token
// (username = account email, password = token) or an OAuth access token, in
// which case the site may be left empty to be discovered from the token.
type JiraProvider struct {
	URL      types.EnvVar `json:"url"      clicky:"type=k8s-url-selector,title=Site URL,source=value,order=2,desc=https://acme.atlassian.net. Required for an API token; an OAuth token discovers it when empty"`
	Username types.EnvVar `json:"username" clicky:"type=k8s-secret-selector,title=Account email,source=value,order=4,desc=With an API token"`
	Password types.EnvVar `json:"password" clicky:"type=k8s-secret-selector,title=API token,format=password,source=secret,order=5,desc=With the account email"`
	Bearer   types.EnvVar `json:"bearer"   clicky:"property=bearer,type=k8s-secret-selector,title=OAuth access token,format=password,source=secret,order=6,desc=Instead of an email and API token"`
	CloudID  string       `json:"cloudID"  clicky:"property=cloudID,title=Cloud ID,order=7,desc=Routes requests through api.atlassian.com; required by scoped API tokens"`
}

// S3Provider uses AWS credentials and region, optionally scoped to a bucket.
type S3Provider struct {
	AWSProvider
	Bucket       string `json:"bucket" clicky:"property=bucket,title=Bucket,order=7,desc=Optional bucket for scoped access"`
	UsePathStyle string `json:"usePathStyle" clicky:"property=usePathStyle,title=Use path-style requests,order=8,desc=Set to true for path-style S3 endpoints"`
}

// tailoredProviders binds each connection type to the struct that drives its
// form. Types without an entry fall back to the base fields (name/namespace/
// properties). Covers the query-provider backends plus the form-shaped backends
// (HTTP-family, SQL, cert/cloud). Kept in sync with allConnectionTypes by the
// drift-guard test.
var tailoredProviders = map[string]any{
	models.ConnectionTypeEmail:      EmailProvider{},
	models.ConnectionTypeHTTP:       HTTPProvider{},
	models.ConnectionTypeOpenSearch: OpenSearchProvider{},
	// Elasticsearch is read by the same searcher as OpenSearch (logs/opensearch
	// speaks both wire protocols), so it wears the same form rather than a
	// near-duplicate of it. Without an entry here the type falls back to the
	// base fields and the connection cannot be given an endpoint at all.
	models.ConnectionTypeElasticSearch: OpenSearchProvider{},
	models.ConnectionTypeOpenTelemetry: OpenTelemetryProvider{},
	models.ConnectionTypePrometheus:    PrometheusProvider{},
	models.ConnectionTypeLoki:          LokiProvider{},
	models.ConnectionTypeJaeger:        JaegerProvider{},
	models.ConnectionTypePostgres:      PostgresProvider{},
	models.ConnectionTypeMySQL:         MySQLProvider{},
	models.ConnectionTypeSQLite:        SQLiteProvider{},
	models.ConnectionTypeSQLServer:     SQLServerProvider{},
	models.ConnectionTypeClickHouse:    ClickHouseProvider{},
	models.ConnectionTypeRedis:         RedisProvider{},
	models.ConnectionTypeKubernetes:    KubernetesProvider{},
	models.ConnectionTypeGCP:           GCPProvider{},
	models.ConnectionTypeAWS:           AWSProvider{},
	models.ConnectionTypeAzure:         AzureProvider{},
	models.ConnectionTypeGCS:           GCSProvider{},
	models.ConnectionTypeGCPKMS:        GCPKMSProvider{},
	models.ConnectionTypeGit:           GitProvider{},
	models.ConnectionTypeJira:          JiraProvider{},
	models.ConnectionTypeGithub:        GithubProvider{},
	models.ConnectionTypeGitlab:        GitlabProvider{},
	models.ConnectionTypeAzureDevops:   AzureDevopsProvider{},
	models.ConnectionTypeS3:            S3Provider{},
}

// TailoredProviderTypes returns the set of connection types that get a tailored
// if/then branch. Exposed for the drift guard test.
func TailoredProviderTypes() map[string]struct{} {
	set := make(map[string]struct{}, len(tailoredProviders))
	for typ := range tailoredProviders {
		set[typ] = struct{}{}
	}
	return set
}
