package catalog

import "strings"

type Option struct {
	Name             string   `json:"name"`
	Help             string   `json:"help"`
	Description      string   `json:"description"`
	Category         string   `json:"category"`
	Protocols        string   `json:"protocols,omitempty"`
	Added            string   `json:"added"`
	Requires         string   `json:"requires,omitempty"`
	Argument         string   `json:"argument,omitempty"`
	Multi            string   `json:"multi"`
	Mutex            string   `json:"mutex,omitempty"`
	Examples         []string `json:"examples,omitempty"`
	Related          []string `json:"related,omitempty"`
	Enum             []string `json:"enum,omitempty"`
	EnumDescriptions []string `json:"enumDescriptions,omitempty"`
	Default          string   `json:"default,omitempty"`
	Group            string   `json:"group"`
	Field            string   `json:"field,omitempty"`
	Kind             string   `json:"kind,omitempty"`
	Secret           bool     `json:"secret,omitempty"`
	File             bool     `json:"file,omitempty"`
}

func (o Option) Supports(scheme string) bool {
	if o.Protocols == "" {
		return true
	}
	family := strings.TrimSuffix(scheme, "s")
	switch scheme {
	case "ws", "wss", "ipfs", "ipns":
		family = "http"
	}
	for _, p := range strings.Fields(strings.ToLower(o.Protocols)) {
		switch p {
		case "dns", "gss/kerberos":
			return scheme != "file"
		case "tls", "ssl":
			if strings.Contains(" https wss ftps imaps pop3s smtps ldaps smbs gophers mqtts ftp smtp imap pop3 ldap http ipfs ipns ", " "+scheme+" ") {
				return true
			}
		case "ipfs":
			return scheme == "ipfs" || scheme == "ipns"
		default:
			if scheme == p || family == p {
				return true
			}
		}
	}
	return false
}
