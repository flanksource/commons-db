package schema

func githubAuthentication(props Schema) Schema {
	app := Schema{
		"required":   []string{"authType"},
		"properties": Schema{"authType": Schema{"const": "github-app"}},
	}
	props["properties"] = Schema{
		"type":           "object",
		"title":          "Authentication",
		"x-clicky-order": 3,
		"properties": Schema{
			"authType": Schema{"type": "string", "title": "Authentication method", "enum": []string{"token", "github-app"},
				"default": "token", "x-enum-display": "segmented", "x-clicky-order": 0,
				"x-enum-labels": map[string]string{"token": "Access token", "github-app": "GitHub App installation"}},
			"organization": Schema{"type": "string", "title": "Repository owner", "x-clicky-order": 3},
		},
		"allOf": []any{Schema{"if": app, "then": Schema{
			"required": []string{"appID", "installationID"},
			"properties": Schema{
				"appID":          Schema{"type": "string", "title": "App ID", "pattern": "^[1-9][0-9]*$", "x-clicky-order": 1},
				"installationID": Schema{"type": "string", "title": "Installation ID", "pattern": "^[1-9][0-9]*$", "x-clicky-order": 2},
			},
		}}},
	}
	credential := func(title string, order int) Schema {
		return Schema{"type": "string", "title": title, "format": "password", "minLength": 1,
			"x-clicky-component": "k8s-secret-selector", "x-clicky-default-source": "secret", "x-clicky-order": order}
	}
	return Schema{
		"if": Schema{"required": []string{"properties"}, "properties": Schema{"properties": app}},
		"then": Schema{"required": []string{"certificate"},
			"properties": Schema{"certificate": credential("GitHub App Private Key", 6)}},
		"else": Schema{"required": []string{"password"},
			"properties": Schema{"password": credential("Access Token", 5)}},
	}
}
