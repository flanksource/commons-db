package query

// lookupRowPath reads a dotted path out of a row. A literal key wins over
// splitting, at every level: after an unwrap rule a document holds keys that
// contain dots themselves (`process.tags` is `{"host.name": ...}`), so
// `process.tags.host.name` is `process` → `tags` → the literal `host.name`.
// It reports false when no reading of the path reaches a value.
func lookupRowPath(document map[string]any, path string) (any, bool) {
	if value, ok := document[path]; ok {
		return value, true
	}
	for index := 0; index < len(path); index++ {
		if path[index] != '.' {
			continue
		}
		nested, ok := document[path[:index]].(map[string]any)
		if !ok {
			continue
		}
		if value, found := lookupRowPath(nested, path[index+1:]); found {
			return value, true
		}
	}
	return nil, false
}
