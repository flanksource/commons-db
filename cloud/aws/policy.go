package aws

import (
	"encoding/json"
	"fmt"
)

// PolicyVersion is the version of the policy language to write.
const PolicyVersion = "2012-10-17"

// PolicyDocument is an IAM trust or permissions policy. It reads every form that
// AWS allows, and writes the one with lists, which means the same.
type PolicyDocument struct {
	Version   string     `json:"Version,omitempty"`
	ID        string     `json:"Id,omitempty"`
	Statement Statements `json:"Statement"`
}

// PolicyStatement is one statement of a PolicyDocument. NotPrincipal, NotAction and
// NotResource are for everything else than what they name.
type PolicyStatement struct {
	Sid          string     `json:"Sid,omitempty"`
	Effect       string     `json:"Effect"`
	Principal    Principals `json:"Principal,omitempty"`
	NotPrincipal Principals `json:"NotPrincipal,omitempty"`
	Action       Values     `json:"Action,omitempty"`
	NotAction    Values     `json:"NotAction,omitempty"`
	Resource     Values     `json:"Resource,omitempty"`
	NotResource  Values     `json:"NotResource,omitempty"`
	// Condition maps an operator to the keys it tests, and each key to its values.
	Condition Conditions `json:"Condition,omitempty"`
}

// Statements are those of a policy, which can also have a single one without a
// list.
type Statements []PolicyStatement

// UnmarshalJSON reads one statement or a list.
func (s *Statements) UnmarshalJSON(raw []byte) error {
	var one PolicyStatement
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		*s = Statements{one}
		return nil
	}
	var many []PolicyStatement
	if err := json.Unmarshal(raw, &many); err != nil {
		return err
	}
	*s = many
	return nil
}

// Values are strings, one of which can stand without a list.
type Values []string

// UnmarshalJSON reads one value or a list. A condition can have numbers and
// booleans without quotes, which IAM compares as text.
func (v *Values) UnmarshalJSON(raw []byte) error {
	if len(raw) == 0 || raw[0] != '[' {
		raw = append(append([]byte{'['}, raw...), ']')
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	out := make(Values, len(items))
	for i, item := range items {
		switch item[0] {
		case '"':
			if err := json.Unmarshal(item, &out[i]); err != nil {
				return err
			}
		case '{', '[', 'n':
			return fmt.Errorf("invalid value in a policy: %s", item)
		default:
			out[i] = string(item)
		}
	}
	*v = out
	return nil
}

// Principals maps a kind of principal, such as AWS, Service or Federated, to its
// names.
type Principals map[string][]string

// UnmarshalJSON reads the names by kind, or "*", which is everybody, like "*" of
// the kind AWS.
func (p *Principals) UnmarshalJSON(raw []byte) error {
	if string(raw) == `"*"` {
		*p = Principals{"AWS": {"*"}}
		return nil
	}
	var kinds map[string]Values
	if err := json.Unmarshal(raw, &kinds); err != nil {
		return err
	}
	*p = lists(kinds)
	return nil
}

// Conditions maps an operator to the keys it tests, and each key to its values.
type Conditions map[string]map[string][]string

// UnmarshalJSON reads conditions whose keys have one value or a list.
func (c *Conditions) UnmarshalJSON(raw []byte) error {
	var operators map[string]map[string]Values
	if err := json.Unmarshal(raw, &operators); err != nil {
		return err
	}
	*c = make(Conditions, len(operators))
	for operator, keys := range operators {
		(*c)[operator] = lists(keys)
	}
	return nil
}

func lists(values map[string]Values) map[string][]string {
	out := make(map[string][]string, len(values))
	for name, value := range values {
		out[name] = value
	}
	return out
}
