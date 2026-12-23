package opensearchinspect

import (
	"slices"
	"strings"
)

// keywordSuffix names the un-analyzed multifield OpenSearch's dynamic mapping
// keeps beside a text field.
const keywordSuffix = ".keyword"

// FieldSet is the mapping of the fields a query names, by name.
type FieldSet map[string]Field

// NewFieldSet indexes a catalog's fields by name.
func NewFieldSet(fields []Field) FieldSet {
	set := make(FieldSet, len(fields))
	for _, field := range fields {
		set[field.Name] = field
	}
	return set
}

// ExactFieldNames is every mapping entry FieldSet.Exact needs to answer for
// names: the fields themselves and the other half of each text/keyword pair.
func ExactFieldNames(names []string) []string {
	var wanted []string
	for _, name := range names {
		if base, ok := strings.CutSuffix(name, keywordSuffix); ok {
			wanted = append(wanted, name, base)
			continue
		}
		wanted = append(wanted, name, name+keywordSuffix)
	}
	slices.Sort(wanted)
	return slices.Compact(wanted)
}

// Exact is the field that holds name's whole values, which is what an exact
// match, a sort and a value list read. listable reports whether that field can
// be sorted and enumerated.
//
// A text field is indexed as words, so its whole values are in its .keyword
// sibling. A name written with .keyword is read from the field itself when this
// index maps that as the keyword. A name the mapping does not settle — unmapped,
// or typed differently across indices — is returned as written.
func (s FieldSet) Exact(name string) (field string, listable bool) {
	mapped, known := s[name]
	if !known {
		base, isKeyword := strings.CutSuffix(name, keywordSuffix)
		if parent, ok := s[base]; isKeyword && ok && parent.is(KeywordType) {
			return base, parent.Aggregatable
		}
		return name, true
	}
	if mapped.Conflicting {
		return name, true
	}
	if !mapped.is(AnalyzedType) {
		return name, mapped.Aggregatable
	}
	if sibling, ok := s[name+keywordSuffix]; ok && sibling.Aggregatable && !sibling.Conflicting {
		return sibling.Name, true
	}
	return name, false
}

// Analyzed reports that name is indexed only as words, so a whole value can
// only be matched as a phrase.
func (s FieldSet) Analyzed(name string) bool {
	return s[name].is(AnalyzedType)
}

func (f Field) is(typed func(string) bool) bool {
	return !f.Conflicting && len(f.Types) == 1 && typed(f.Types[0])
}

// AnalyzedType reports a mapping type indexed as words.
func AnalyzedType(fieldType string) bool {
	return fieldType == "text" || fieldType == "match_only_text" || fieldType == "search_as_you_type"
}

// KeywordType reports a mapping type indexed as one whole value.
func KeywordType(fieldType string) bool {
	return fieldType == "keyword" || fieldType == "constant_keyword" || fieldType == "wildcard" || fieldType == "ip"
}
