package types

import (
	"database/sql/driver"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

const EnvVarType = "env_var"

// +kubebuilder:object:generate=true
type EnvVar struct {
	Name        string        `json:"name,omitempty" yaml:"name,omitempty" protobuf:"bytes,1,opt,name=name"`
	ValueStatic string        `json:"value,omitempty" yaml:"value,omitempty" protobuf:"bytes,2,opt,name=value" template:"true"`
	ValueFrom   *EnvVarSource `json:"valueFrom,omitempty" yaml:"valueFrom,omitempty" protobuf:"bytes,3,opt,name=valueFrom"`
}

// With* interfaces provide a mechanism for connections to have their values overwritten by values specified lower in the
// heirachy

type WithUsernamePassword interface {
	GetUsername() EnvVar
	GetPassword() EnvVar
}

type WithCertificate interface {
	GetCertificate() EnvVar
}

type WithURL interface {
	GetURL() EnvVar
}

type WithProperties interface {
	GetProperties() map[string]string
}

type GetEnvVarFromCache interface {
	GetEnvValueFromCache(e EnvVar, namespace string) (string, error)
}

func (e EnvVar) String() string {
	if e.ValueFrom == nil {
		return e.ValueStatic
	}
	return e.ValueFrom.String()
}

func (e EnvVar) IsEmpty() bool {
	return e.ValueStatic == "" && (e.ValueFrom == nil || e.ValueFrom.IsEmpty())
}

// JSONSchema renders EnvVar as a plain string in generated schemas: its value
// round-trips as secret://name/key, configmap://name/key, or a literal, so the
// form stores a single string. The widget is selected per field via the
// clicky:"type=..." struct tag. Implements clicky/rpc.SchemaDescriber.
func (EnvVar) JSONSchema() map[string]any { return map[string]any{"type": "string"} }

// +kubebuilder:object:generate=true
type EnvVarSource struct {
	// ServiceAccount specifies the service account whose token should be fetched
	ServiceAccount  *string               `json:"serviceAccount,omitempty" yaml:"serviceAccount,omitempty" protobuf:"bytes,1,opt,name=serviceAccount"`
	HelmRef         *HelmRefKeySelector   `json:"helmRef,omitempty" yaml:"helmRef,omitempty" protobuf:"bytes,2,opt,name=helmRef"`
	ConfigMapKeyRef *ConfigMapKeySelector `json:"configMapKeyRef,omitempty" yaml:"configMapKeyRef,omitempty" protobuf:"bytes,3,opt,name=configMapKeyRef"`
	SecretKeyRef    *SecretKeySelector    `json:"secretKeyRef,omitempty" yaml:"secretKeyRef,omitempty" protobuf:"bytes,4,opt,name=secretKeyRef"`
	// OnePassword is a 1Password secret reference of the form
	// op://<vault>/<item>/<field>. It is resolved via the `op` CLI — with a
	// service-account token when OP_SERVICE_ACCOUNT_TOKEN is set, otherwise the
	// ambient CLI session.
	OnePassword *string `json:"onePassword,omitempty" yaml:"onePassword,omitempty" protobuf:"bytes,5,opt,name=onePassword"`
	// OIDC exchanges the identity of a workload for an access token.
	OIDC *OIDCSource `json:"oidc,omitempty" yaml:"oidc,omitempty" protobuf:"bytes,6,opt,name=oidc"`
	// Connection is the credential of another connection, such as one that a
	// connection plugin answers: connection://[<namespace or plugin type>/]<name>.
	// +kubebuilder:validation:Pattern=`^connection://`
	Connection *string `json:"connection,omitempty" yaml:"connection,omitempty" protobuf:"bytes,7,opt,name=connection"`
	// GitCredential is the password that git's credential helpers have for a
	// host: git-credential://<host>[/<path>][?username=<username>].
	// +kubebuilder:validation:Pattern=`^git-credential://`
	GitCredential *string `json:"gitCredential,omitempty" yaml:"gitCredential,omitempty" protobuf:"bytes,8,opt,name=gitCredential"`
	// Keychain is an item of the operating system's keychain:
	// keychain://<service>/<account>.
	// +kubebuilder:validation:Pattern=`^keychain://`
	Keychain *string `json:"keychain,omitempty" yaml:"keychain,omitempty" protobuf:"bytes,9,opt,name=keychain"`
}

// OnePasswordScheme prefixes a 1Password secret reference (op://vault/item/field).
const OnePasswordScheme = "op://"

func (e EnvVarSource) IsEmpty() bool {
	return (e.ServiceAccount == nil || *e.ServiceAccount == "") &&
		(e.HelmRef == nil || e.HelmRef.IsEmpty()) &&
		(e.ConfigMapKeyRef == nil || e.ConfigMapKeyRef.IsEmpty()) &&
		(e.SecretKeyRef == nil || e.SecretKeyRef.IsEmpty()) &&
		(e.OnePassword == nil || *e.OnePassword == "") &&
		e.OIDC == nil &&
		(e.Connection == nil || *e.Connection == "") &&
		(e.GitCredential == nil || *e.GitCredential == "") &&
		(e.Keychain == nil || *e.Keychain == "")
}

func (e EnvVarSource) String() string {
	if e.ConfigMapKeyRef != nil {
		return "configmap://" + e.ConfigMapKeyRef.String()
	}
	if e.SecretKeyRef != nil {
		return "secret://" + e.SecretKeyRef.String()
	}
	if e.ServiceAccount != nil {
		return "serviceaccount://" + *e.ServiceAccount
	}
	if e.HelmRef != nil {
		return "helm://" + e.HelmRef.String()
	}
	if e.OnePassword != nil {
		return *e.OnePassword
	}
	if e.OIDC != nil {
		return e.OIDC.String()
	}
	if e.Connection != nil && *e.Connection != "" {
		return connectionString(*e.Connection)
	}
	if e.GitCredential != nil && *e.GitCredential != "" {
		if _, err := ParseGitCredentialReference(*e.GitCredential); err != nil {
			return GitCredentialScheme
		}
		return *e.GitCredential
	}
	if e.Keychain != nil && *e.Keychain != "" {
		if _, err := ParseKeychainReference(*e.Keychain); err != nil {
			return KeychainScheme
		}
		return *e.Keychain
	}
	return ""
}

// +kubebuilder:object:generate=true
type HelmRefKeySelector struct {
	LocalObjectReference `json:",inline" yaml:",inline" protobuf:"bytes,1,opt,name=localObjectReference"`
	// Key is a JSONPath expression used to fetch the key from the merged JSON.
	Key string `json:"key" yaml:"key" protobuf:"bytes,2,opt,name=key"`
}

func (e HelmRefKeySelector) IsEmpty() bool {
	return e.Key == ""
}

func (c HelmRefKeySelector) String() string {
	return c.Name + "/" + c.Key
}

// +kubebuilder:object:generate=true
type ConfigMapKeySelector struct {
	LocalObjectReference `json:",inline" yaml:",inline" protobuf:"bytes,1,opt,name=localObjectReference"`
	Key                  string `json:"key" yaml:"key" protobuf:"bytes,2,opt,name=key"`
}

func (c ConfigMapKeySelector) IsEmpty() bool {
	return c.Key == ""
}

func (c ConfigMapKeySelector) String() string {
	return c.Name + "/" + c.Key
}

// +kubebuilder:object:generate=true
type SecretKeySelector struct {
	LocalObjectReference `json:",inline" yaml:",inline" protobuf:"bytes,1,opt,name=localObjectReference"`
	Key                  string `json:"key" yaml:"key" protobuf:"bytes,2,opt,name=key"`
}

func (s SecretKeySelector) IsEmpty() bool {
	return s.Key == ""
}

func (s SecretKeySelector) String() string {
	return s.Name + "/" + s.Key
}

// +kubebuilder:object:generate=true
type LocalObjectReference struct {
	Name string `json:"name,omitempty" yaml:"name,omitempty" protobuf:"bytes,1,opt,name=name"`
}

// GormDataType gorm common data type
func (EnvVar) GormDataType() string {
	return EnvVarType
}

// GormDBDataType gorm db data type
func (EnvVar) GormDBDataType(db *gorm.DB, field *schema.Field) string {
	switch db.Dialector.Name() {
	case SqliteType:
		return TextType
	case MysqlType:
		return TextType
	case PostgresType:
		return TextType
	}

	return ""
}

// Value return string value, implement driver.Valuer interface
func (e EnvVar) Value() (driver.Value, error) {
	if e.ValueFrom == nil {
		return e.ValueStatic, nil
	}
	if e.ValueFrom.OIDC != nil {
		if err := e.ValueFrom.OIDC.Validate(); err != nil {
			return nil, err
		}
	}
	if e.ValueFrom.Connection != nil && *e.ValueFrom.Connection != "" {
		if err := ValidateConnectionReference(*e.ValueFrom.Connection); err != nil {
			return nil, err
		}
	}
	if e.ValueFrom.GitCredential != nil && *e.ValueFrom.GitCredential != "" {
		if _, err := ParseGitCredentialReference(*e.ValueFrom.GitCredential); err != nil {
			return nil, err
		}
	}
	if e.ValueFrom.Keychain != nil && *e.ValueFrom.Keychain != "" {
		if _, err := ParseKeychainReference(*e.ValueFrom.Keychain); err != nil {
			return nil, err
		}
	}
	return e.ValueFrom.String(), nil
}

// Scan scan value into string, implements sql.Scanner interface
func (e *EnvVar) Scan(value any) error {
	switch v := value.(type) {
	case string:
		if strings.HasPrefix(v, "configmap://") {
			if len(strings.Split(v, "/")) != 4 {
				return fmt.Errorf("invalid configmap reference: %s", v)
			}
			*e = EnvVar{
				ValueFrom: &EnvVarSource{
					ConfigMapKeyRef: &ConfigMapKeySelector{
						LocalObjectReference: LocalObjectReference{
							Name: strings.Split(v, "/")[2],
						},
						Key: strings.Split(v, "/")[3],
					},
				},
			}
			return nil
		}

		if strings.HasPrefix(v, "secret://") {
			if len(strings.Split(v, "/")) != 4 {
				return fmt.Errorf("invalid secret reference: %s", v)
			}
			*e = EnvVar{
				ValueFrom: &EnvVarSource{
					SecretKeyRef: &SecretKeySelector{
						LocalObjectReference: LocalObjectReference{
							Name: strings.Split(v, "/")[2],
						},
						Key: strings.Split(v, "/")[3],
					},
				},
			}
			return nil
		}

		if strings.HasPrefix(v, "helm://") {
			if len(strings.Split(v, "/")) != 4 {
				return fmt.Errorf("invalid helm reference: %s", v)
			}
			*e = EnvVar{
				ValueFrom: &EnvVarSource{
					HelmRef: &HelmRefKeySelector{
						LocalObjectReference: LocalObjectReference{
							Name: strings.Split(v, "/")[2],
						},
						Key: strings.Split(v, "/")[3],
					},
				},
			}
			return nil
		}

		if strings.HasPrefix(v, "serviceaccount://") {
			segments := strings.Split(v, "/")
			if len(segments) != 3 || segments[2] == "" {
				return fmt.Errorf("invalid service account reference: %s", v)
			}
			*e = EnvVar{
				ValueFrom: &EnvVarSource{
					ServiceAccount: &segments[2],
				},
			}
			return nil
		}

		if strings.HasPrefix(v, OnePasswordScheme) {
			// A 1Password reference is op://<vault>/<item>/<field>[/<section-field>...],
			// so it has at least a vault, item and field after the scheme.
			if len(strings.Split(strings.TrimPrefix(v, OnePasswordScheme), "/")) < 3 {
				return fmt.Errorf("invalid 1password reference (want op://vault/item/field): %s", v)
			}
			ref := v
			*e = EnvVar{
				ValueFrom: &EnvVarSource{
					OnePassword: &ref,
				},
			}
			return nil
		}

		source, err := scanAccessReference(v)
		if err != nil {
			return err
		}
		if source != nil {
			*e = EnvVar{ValueFrom: source}
			return nil
		}

		*e = EnvVar{
			ValueStatic: v,
		}
		return nil
	default:
		return fmt.Errorf("invalid value type: %T", value)
	}
}

// scanAccessReference reads a reference to a credential that the process gets by
// who it is, or nil for anything else.
func scanAccessReference(v string) (*EnvVarSource, error) {
	var err error
	switch {
	case strings.HasPrefix(v, OIDCScheme):
		source, err := parseOIDCSource(v)
		if err != nil {
			return nil, err
		}
		return &EnvVarSource{OIDC: source}, nil
	case strings.HasPrefix(v, ConnectionScheme):
		if err = ValidateConnectionReference(v); err == nil {
			return &EnvVarSource{Connection: &v}, nil
		}
	case strings.HasPrefix(v, GitCredentialScheme):
		if _, err = ParseGitCredentialReference(v); err == nil {
			return &EnvVarSource{GitCredential: &v}, nil
		}
	case strings.HasPrefix(v, KeychainScheme):
		if _, err = ParseKeychainReference(v); err == nil {
			return &EnvVarSource{Keychain: &v}, nil
		}
	}
	return nil, err
}

// +kubebuilder:object:generate=true
type ValueExpression struct {
	Expr CelExpression `yaml:"expr,omitempty" json:"expr,omitempty"`

	// Value is a static value
	Value string `yaml:"value,omitempty" json:"value,omitempty"`
}

func (t ValueExpression) Empty() bool {
	return t.Value == "" && t.Expr == ""
}

// EnvVarResourceSelector is used to select a resource.
// At least one of the fields must be specified.
// +kubebuilder:object:generate=true
type EnvVarResourceSelector struct {
	Agent         ValueExpression   `yaml:"agent,omitempty" json:"agent,omitempty"`
	Scope         string            `yaml:"scope,omitempty" json:"scope,omitempty"`
	Cache         string            `yaml:"cache,omitempty" json:"cache,omitempty"`
	ID            ValueExpression   `yaml:"id,omitempty" json:"id,omitempty"`
	Name          ValueExpression   `yaml:"name,omitempty" json:"name,omitempty"`
	Namespace     ValueExpression   `yaml:"namespace,omitempty" json:"namespace,omitempty"`
	Types         []ValueExpression `yaml:"types,omitempty" json:"types,omitempty"`
	Statuses      []ValueExpression `yaml:"statuses,omitempty" json:"statuses,omitempty"`
	Healths       []ValueExpression `yaml:"healths,omitempty" json:"healths,omitempty"`
	TagSelector   ValueExpression   `yaml:"tagSelector,omitempty" json:"tagSelector,omitempty"`
	LabelSelector ValueExpression   `yaml:"labelSelector,omitempty" json:"labelSelector,omitempty"`
	FieldSelector ValueExpression   `json:"fieldSelector,omitempty" yaml:"fieldSelector,omitempty"`
}

func (t EnvVarResourceSelector) Empty() bool {
	return t.Agent.Empty() && t.Scope == "" && t.Cache == "" && t.ID.Empty() &&
		t.Name.Empty() && t.Namespace.Empty() && len(t.Types) == 0 && len(t.Statuses) == 0 &&
		len(t.Healths) == 0 && t.TagSelector.Empty() && t.LabelSelector.Empty() && t.FieldSelector.Empty()
}
