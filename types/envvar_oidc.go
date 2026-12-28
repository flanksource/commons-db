package types

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// OIDCScheme prefixes the string form of an OIDCSource:
// oidc://<identity>?target=<target>&<parameter>=<value>...
const OIDCScheme = "oidc://"

// The identities of an OIDCSource, as its string form names them.
const (
	OIDCIdentityServiceAccount = "serviceaccount"
	OIDCIdentityEKSPodIdentity = "eks-pod-identity"
	OIDCIdentityEC2Instance    = "ec2-instance"
	OIDCIdentitySPIFFE         = "spiffe"
	OIDCIdentityGCP            = "gcp"
	OIDCIdentityAzure          = "azure"
)

// The targets of an OIDCSource, as its string form names them.
const (
	OIDCTargetExchange = "exchange"
	OIDCTargetGCP      = "gcp"
	OIDCTargetAzure    = "azure"
)

// OIDCSource gets an access token in exchange for the identity that a workload
// already has. It has exactly one of Exchange, GCP and Azure.
// +kubebuilder:object:generate=true
type OIDCSource struct {
	Identity OIDCIdentity `json:"identity" yaml:"identity" protobuf:"bytes,1,opt,name=identity"`
	// Exchange asks any provider that has OAuth 2.0 token exchange (RFC 8693).
	Exchange *OIDCExchange `json:"exchange,omitempty" yaml:"exchange,omitempty" protobuf:"bytes,2,opt,name=exchange"`
	// GCP gives a Google access token.
	GCP *OIDCGCPTarget `json:"gcp,omitempty" yaml:"gcp,omitempty" protobuf:"bytes,3,opt,name=gcp"`
	// Azure gives a Microsoft Entra access token.
	Azure *OIDCAzureTarget `json:"azure,omitempty" yaml:"azure,omitempty" protobuf:"bytes,4,opt,name=azure"`
}

// OIDCIdentity is who the token to exchange is about. It has exactly one of its
// kinds.
// +kubebuilder:object:generate=true
type OIDCIdentity struct {
	// Audience of the token to exchange. The GCP and Azure targets have a default. A
	// token file has its own audience, and does not take one.
	Audience string `json:"audience,omitempty" yaml:"audience,omitempty" protobuf:"bytes,1,opt,name=audience"`
	// ServiceAccount is a Kubernetes service account.
	ServiceAccount *OIDCServiceAccount `json:"serviceAccount,omitempty" yaml:"serviceAccount,omitempty" protobuf:"bytes,2,opt,name=serviceAccount"`
	// EKSPodIdentity is the AWS role that EKS Pod Identity gives this pod. The account
	// needs outbound web identity federation.
	EKSPodIdentity *OIDCEKSPodIdentity `json:"eksPodIdentity,omitempty" yaml:"eksPodIdentity,omitempty" protobuf:"bytes,3,opt,name=eksPodIdentity"`
	// SPIFFE is a workload that has a JWT-SVID.
	SPIFFE *OIDCSPIFFE `json:"spiffe,omitempty" yaml:"spiffe,omitempty" protobuf:"bytes,4,opt,name=spiffe"`
	// GCP is the service account of this GKE pod or virtual machine.
	GCP *OIDCGCPIdentity `json:"gcp,omitempty" yaml:"gcp,omitempty" protobuf:"bytes,5,opt,name=gcp"`
	// Azure is the workload identity of this AKS pod, or else its managed identity.
	Azure *OIDCAzureIdentity `json:"azure,omitempty" yaml:"azure,omitempty" protobuf:"bytes,6,opt,name=azure"`
	// EC2Instance is the AWS role of this instance, by IMDSv2. In a pod that is the
	// role of its node. The account needs outbound web identity federation.
	EC2Instance *OIDCEC2Instance `json:"ec2Instance,omitempty" yaml:"ec2Instance,omitempty" protobuf:"bytes,7,opt,name=ec2Instance"`
}

// OIDCServiceAccount has exactly one of Name and TokenFile.
// +kubebuilder:object:generate=true
type OIDCServiceAccount struct {
	// Name of a service account in the namespace of the reference.
	Name string `json:"name,omitempty" yaml:"name,omitempty" protobuf:"bytes,1,opt,name=name"`
	// TokenFile is a projected token of this pod.
	TokenFile string `json:"tokenFile,omitempty" yaml:"tokenFile,omitempty" protobuf:"bytes,2,opt,name=tokenFile"`
}

// +kubebuilder:object:generate=true
type OIDCEKSPodIdentity struct {
	// Region is AWS_REGION when it is empty.
	Region string `json:"region,omitempty" yaml:"region,omitempty" protobuf:"bytes,1,opt,name=region"`
}

// +kubebuilder:object:generate=true
type OIDCEC2Instance struct {
	// Region is AWS_REGION when it is empty, or else that of the instance.
	Region string `json:"region,omitempty" yaml:"region,omitempty" protobuf:"bytes,1,opt,name=region"`
}

// OIDCSPIFFE reads a JWT-SVID from a file or else from the Workload API.
// +kubebuilder:object:generate=true
type OIDCSPIFFE struct {
	TokenFile string `json:"tokenFile,omitempty" yaml:"tokenFile,omitempty" protobuf:"bytes,1,opt,name=tokenFile"`
	// Socket of the Workload API, such as unix:///run/spire/agent.sock. It is
	// SPIFFE_ENDPOINT_SOCKET when it is empty.
	Socket string `json:"socket,omitempty" yaml:"socket,omitempty" protobuf:"bytes,2,opt,name=socket"`
	// ID picks one of the workload's SPIFFE IDs, and is its default one when it is empty.
	ID string `json:"id,omitempty" yaml:"id,omitempty" protobuf:"bytes,3,opt,name=id"`
}

// +kubebuilder:object:generate=true
type OIDCGCPIdentity struct{}

// +kubebuilder:object:generate=true
type OIDCAzureIdentity struct {
	// ClientID is AZURE_CLIENT_ID when it is empty.
	ClientID string `json:"clientID,omitempty" yaml:"clientID,omitempty" protobuf:"bytes,1,opt,name=clientID"`
}

// OIDCExchange has exactly one of Issuer and TokenURL.
// +kubebuilder:object:generate=true
type OIDCExchange struct {
	// Issuer has a configuration that says where it gives tokens.
	Issuer   string `json:"issuer,omitempty" yaml:"issuer,omitempty" protobuf:"bytes,1,opt,name=issuer"`
	TokenURL string `json:"tokenURL,omitempty" yaml:"tokenURL,omitempty" protobuf:"bytes,2,opt,name=tokenURL"`
	// Audience of the access token.
	Audience string   `json:"audience,omitempty" yaml:"audience,omitempty" protobuf:"bytes,3,opt,name=audience"`
	Scopes   []string `json:"scopes,omitempty" yaml:"scopes,omitempty" protobuf:"bytes,4,rep,name=scopes"`
	ClientID string   `json:"clientID,omitempty" yaml:"clientID,omitempty" protobuf:"bytes,5,opt,name=clientID"`
	// ClientSecretRef proves the client, for a provider that wants more than the token.
	ClientSecretRef *SecretKeySelector `json:"clientSecretRef,omitempty" yaml:"clientSecretRef,omitempty" protobuf:"bytes,6,opt,name=clientSecretRef"`
}

// +kubebuilder:object:generate=true
type OIDCGCPTarget struct {
	// Provider is projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>.
	// Only the GCP identity can go without: its access token is that of the metadata server.
	Provider string `json:"provider,omitempty" yaml:"provider,omitempty" protobuf:"bytes,1,opt,name=provider"`
	// ServiceAccount is the email of the account to act as.
	ServiceAccount string `json:"serviceAccount,omitempty" yaml:"serviceAccount,omitempty" protobuf:"bytes,2,opt,name=serviceAccount"`
	// Scopes are https://www.googleapis.com/auth/cloud-platform when there are none.
	Scopes []string `json:"scopes,omitempty" yaml:"scopes,omitempty" protobuf:"bytes,3,rep,name=scopes"`
}

// +kubebuilder:object:generate=true
type OIDCAzureTarget struct {
	// TenantID and ClientID are of the application with the federated credential. Only
	// the Azure identity can go without both: its access token is the platform's own.
	TenantID string `json:"tenantID,omitempty" yaml:"tenantID,omitempty" protobuf:"bytes,1,opt,name=tenantID"`
	ClientID string `json:"clientID,omitempty" yaml:"clientID,omitempty" protobuf:"bytes,2,opt,name=clientID"`
	// Scope is such as https://vault.azure.net/.default.
	Scope string `json:"scope" yaml:"scope" protobuf:"bytes,3,opt,name=scope"`
	// Authority is that of a sovereign cloud.
	Authority string `json:"authority,omitempty" yaml:"authority,omitempty" protobuf:"bytes,4,opt,name=authority"`
}

// Kind names the one identity there is.
func (i OIDCIdentity) Kind() (string, error) {
	return onlyOne("identity", map[string]bool{
		OIDCIdentityServiceAccount: i.ServiceAccount != nil, OIDCIdentityEKSPodIdentity: i.EKSPodIdentity != nil, OIDCIdentityEC2Instance: i.EC2Instance != nil,
		OIDCIdentitySPIFFE: i.SPIFFE != nil, OIDCIdentityGCP: i.GCP != nil, OIDCIdentityAzure: i.Azure != nil,
	})
}

// Target names the one target there is.
func (o OIDCSource) Target() (string, error) {
	return onlyOne("target", map[string]bool{
		OIDCTargetExchange: o.Exchange != nil, OIDCTargetGCP: o.GCP != nil, OIDCTargetAzure: o.Azure != nil,
	})
}

func onlyOne(what string, has map[string]bool) (string, error) {
	var set, all []string
	for name, ok := range has {
		all = append(all, name)
		if ok {
			set = append(set, name)
		}
	}
	if len(set) == 1 {
		return set[0], nil
	}
	slices.Sort(set)
	slices.Sort(all)
	return "", fmt.Errorf("oidc: want exactly one %s of %s, got %d [%s]", what, strings.Join(all, ", "), len(set), strings.Join(set, ", "))
}

// TokenFile is where the token to exchange is, when it is in a file.
func (i OIDCIdentity) TokenFile() string {
	switch {
	case i.ServiceAccount != nil:
		return i.ServiceAccount.TokenFile
	case i.SPIFFE != nil:
		return i.SPIFFE.TokenFile
	}
	return ""
}

// PlatformToken reports whether the cloud that this runs on gives the access token
// itself, with nothing left to exchange.
func (o OIDCSource) PlatformToken() bool {
	return o.Identity.GCP != nil && o.GCP != nil && o.GCP.Provider == "" ||
		o.Identity.Azure != nil && o.Azure != nil && o.Azure.TenantID == ""
}

// Validate says what is missing, or does not go together.
func (o OIDCSource) Validate() error {
	if _, err := o.Identity.Kind(); err != nil {
		return err
	}
	if _, err := o.Target(); err != nil {
		return err
	}
	if account := o.Identity.ServiceAccount; account != nil && (account.Name == "") == (account.TokenFile == "") {
		return errors.New("oidc: a serviceAccount identity has either a name or a tokenFile")
	}
	if spiffe := o.Identity.SPIFFE; spiffe != nil && spiffe.TokenFile != "" && (spiffe.Socket != "" || spiffe.ID != "") {
		return errors.New("oidc: a spiffe identity has either a tokenFile, or a socket and an id")
	}
	if o.Identity.Audience != "" && (o.Identity.TokenFile() != "" || o.PlatformToken()) {
		return errors.New("oidc: identity.audience cannot be chosen for a token file, or for the platform's own access token")
	}
	switch {
	case o.Exchange != nil:
		return o.validateExchange()
	case o.GCP != nil:
		return o.validateGCP()
	}
	return o.validateAzure()
}

func (o OIDCSource) validateExchange() error {
	switch {
	case (o.Exchange.Issuer == "") == (o.Exchange.TokenURL == ""):
		return errors.New("oidc: exchange has either an issuer or a tokenURL")
	case o.Identity.Audience == "" && o.Identity.TokenFile() == "":
		return errors.New("oidc: exchange needs identity.audience, which is who takes the token to exchange")
	case o.Exchange.ClientSecretRef != nil && (o.Exchange.ClientSecretRef.Name == "" || o.Exchange.ClientSecretRef.Key == "" || o.Exchange.ClientID == ""):
		return errors.New("oidc: exchange.clientSecretRef needs a name, a key and exchange.clientID")
	}
	return validateScopes(o.Exchange.Scopes)
}

func (o OIDCSource) validateGCP() error {
	if o.GCP.Provider == "" && !o.PlatformToken() {
		return errors.New("oidc: gcp needs a provider, unless the identity is gcp too")
	}
	if !o.PlatformToken() && o.Identity.Azure != nil && o.Identity.Audience == "" {
		return errors.New("oidc: gcp needs identity.audience for an azure identity: the application ID URI that the provider allows")
	}
	if o.PlatformToken() && o.GCP.ServiceAccount != "" {
		return errors.New("oidc: gcp.serviceAccount needs a provider: the metadata server only gives tokens of the pod's own account")
	}
	return validateScopes(o.GCP.Scopes)
}

func (o OIDCSource) validateAzure() error {
	switch {
	case validateScopes([]string{o.Azure.Scope}) != nil:
		return errors.New("oidc: azure needs one scope, such as https://vault.azure.net/.default")
	case o.PlatformToken() && (o.Azure.ClientID != "" || o.Azure.Authority != ""):
		return errors.New("oidc: azure.clientID and azure.authority need azure.tenantID; the platform's own identity is identity.azure.clientID")
	case !o.PlatformToken() && (o.Azure.TenantID == "" || o.Azure.ClientID == ""):
		return errors.New("oidc: azure needs a tenantID and a clientID, unless the identity is azure too")
	}
	return nil
}

func validateScopes(scopes []string) error {
	for _, scope := range scopes {
		if scope == "" || strings.ContainsAny(scope, " \t\r\n") {
			return fmt.Errorf("oidc: invalid scope %q", scope)
		}
	}
	return nil
}

// oidcParameter is a parameter of the string form, and the field that it is.
type oidcParameter struct {
	name  string
	field *string
}

// oidcLists are the fields that the string form has in other shapes.
type oidcLists struct{ scope, secret string }

// parameters are those that the identity and the target take.
func (o *OIDCSource) parameters(lists *oidcLists) []oidcParameter {
	out := []oidcParameter{{"identity_audience", &o.Identity.Audience}}
	if v := o.Identity.ServiceAccount; v != nil {
		out = append(out, oidcParameter{"name", &v.Name}, oidcParameter{"token_file", &v.TokenFile})
	}
	if v := o.Identity.EKSPodIdentity; v != nil {
		out = append(out, oidcParameter{"region", &v.Region})
	}
	if v := o.Identity.EC2Instance; v != nil {
		out = append(out, oidcParameter{"region", &v.Region})
	}
	if v := o.Identity.SPIFFE; v != nil {
		out = append(out, oidcParameter{"token_file", &v.TokenFile}, oidcParameter{"socket", &v.Socket}, oidcParameter{"id", &v.ID})
	}
	if v := o.Identity.Azure; v != nil {
		out = append(out, oidcParameter{"identity_client_id", &v.ClientID})
	}
	if v := o.Exchange; v != nil {
		out = append(out, oidcParameter{"issuer", &v.Issuer}, oidcParameter{"token_url", &v.TokenURL}, oidcParameter{"audience", &v.Audience},
			oidcParameter{"scope", &lists.scope}, oidcParameter{"client_id", &v.ClientID}, oidcParameter{"client_secret", &lists.secret})
	}
	if v := o.GCP; v != nil {
		out = append(out, oidcParameter{"provider", &v.Provider}, oidcParameter{"service_account", &v.ServiceAccount}, oidcParameter{"scope", &lists.scope})
	}
	if v := o.Azure; v != nil {
		out = append(out, oidcParameter{"tenant_id", &v.TenantID}, oidcParameter{"client_id", &v.ClientID},
			oidcParameter{"scope", &v.Scope}, oidcParameter{"authority", &v.Authority})
	}
	return out
}

// String is oidc://<identity>?target=<target>&..., with its parameters sorted. Only
// a source that is valid has one that can be read back.
func (o OIDCSource) String() string {
	identity, _ := o.Identity.Kind()
	target, _ := o.Target()
	var lists oidcLists
	if o.Exchange != nil {
		lists.scope = strings.Join(o.Exchange.Scopes, " ")
		if o.Exchange.ClientSecretRef != nil {
			lists.secret = "secret://" + o.Exchange.ClientSecretRef.String()
		}
	}
	if o.GCP != nil {
		lists.scope = strings.Join(o.GCP.Scopes, " ")
	}
	query := url.Values{"target": {target}}
	for _, parameter := range o.parameters(&lists) {
		if *parameter.field != "" {
			query.Set(parameter.name, *parameter.field)
		}
	}
	return OIDCScheme + identity + "?" + query.Encode()
}

// parseOIDCSource reads the string form. Its errors do not repeat values, since
// somebody can put a secret where a reference should be.
func parseOIDCSource(value string) (*OIDCSource, error) {
	identity, raw, _ := strings.Cut(strings.TrimPrefix(value, OIDCScheme), "?")
	query, err := url.ParseQuery(raw)
	if err != nil {
		return nil, errors.New("invalid oidc reference: its parameters are not a URL query")
	}
	var out OIDCSource
	switch identity {
	case OIDCIdentityServiceAccount:
		out.Identity.ServiceAccount = &OIDCServiceAccount{}
	case OIDCIdentityEKSPodIdentity:
		out.Identity.EKSPodIdentity = &OIDCEKSPodIdentity{}
	case OIDCIdentityEC2Instance:
		out.Identity.EC2Instance = &OIDCEC2Instance{}
	case OIDCIdentitySPIFFE:
		out.Identity.SPIFFE = &OIDCSPIFFE{}
	case OIDCIdentityGCP:
		out.Identity.GCP = &OIDCGCPIdentity{}
	case OIDCIdentityAzure:
		out.Identity.Azure = &OIDCAzureIdentity{}
	default:
		return nil, errors.New("invalid oidc reference: want oidc://<identity>?target=<target>, with an identity of serviceaccount, eks-pod-identity, ec2-instance, spiffe, gcp or azure")
	}
	switch query.Get("target") {
	case OIDCTargetExchange:
		out.Exchange = &OIDCExchange{}
	case OIDCTargetGCP:
		out.GCP = &OIDCGCPTarget{}
	case OIDCTargetAzure:
		out.Azure = &OIDCAzureTarget{}
	default:
		return nil, errors.New("invalid oidc reference: want a target of exchange, gcp or azure")
	}
	if err := out.setParameters(query); err != nil {
		return nil, fmt.Errorf("invalid oidc reference: %w", err)
	}
	return &out, out.Validate()
}

func (o *OIDCSource) setParameters(query url.Values) error {
	var lists oidcLists
	known := map[string]*string{"target": new(string)}
	for _, parameter := range o.parameters(&lists) {
		known[parameter.name] = parameter.field
	}
	for name, values := range query {
		field, ok := known[name]
		if !ok {
			return fmt.Errorf("unknown parameter %q for this identity and target", name)
		}
		if len(values) != 1 {
			return fmt.Errorf("parameter %q is there %d times", name, len(values))
		}
		*field = values[0]
	}
	var scopes []string
	if lists.scope != "" {
		scopes = strings.Fields(lists.scope)
	}
	if o.GCP != nil {
		o.GCP.Scopes = scopes
	}
	if o.Exchange == nil {
		return nil
	}
	o.Exchange.Scopes = scopes
	if lists.secret == "" {
		return nil
	}
	name, key, _ := strings.Cut(strings.TrimPrefix(lists.secret, "secret://"), "/")
	if !strings.HasPrefix(lists.secret, "secret://") || name == "" || key == "" || strings.Contains(key, "/") {
		return errors.New("client_secret has to be secret://name/key, and not a secret itself")
	}
	o.Exchange.ClientSecretRef = &SecretKeySelector{LocalObjectReference: LocalObjectReference{Name: name}, Key: key}
	return nil
}
