package query

// OutputFormat is one render target a profile can list in Profile.Output.
type OutputFormat struct {
	Name        string
	Description string
}

// OutputFormats is the closed set of values Profile.Output accepts, in the order
// a form offers them. The names are what Result.Render and the export endpoint
// negotiate: "excel" is the spreadsheet format ("xlsx" is only its file extension
// and a request alias), and "table" is the terminal table.
var OutputFormats = []OutputFormat{
	{Name: "table", Description: "Aligned text table, as printed in a terminal"},
	{Name: "json", Description: "JSON array with one object per row"},
	{Name: "ndjson", Description: "Newline-delimited JSON, one row per line"},
	{Name: "csv", Description: "Comma-separated values with a header row"},
	{Name: "yaml", Description: "YAML list with one mapping per row"},
	{Name: "markdown", Description: "Markdown table"},
	{Name: "html", Description: "Styled HTML table that keeps the profile's column styles"},
	{Name: "excel", Description: "Excel workbook (.xlsx)"},
	{Name: "pdf", Description: "PDF document; capped at a fixed number of rows"},
}

// OutputFormatNames lists the names in OutputFormats.
func OutputFormatNames() []string {
	names := make([]string, len(OutputFormats))
	for i, format := range OutputFormats {
		names[i] = format.Name
	}
	return names
}

// OutputFormatDescriptions maps each name in OutputFormats to its description.
func OutputFormatDescriptions() map[string]string {
	descriptions := make(map[string]string, len(OutputFormats))
	for _, format := range OutputFormats {
		descriptions[format.Name] = format.Description
	}
	return descriptions
}
