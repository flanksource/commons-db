package tracequery

import (
	"encoding/json"

	"github.com/flanksource/clicky/formatters/htmlapp"
)

// publicUI is the published clicky-ui whose trace view the interactive export
// opens with. Pinned, so that a saved file keeps rendering as it did.
const publicUI = "@flanksource/clicky-ui@0.3.124"

const interactiveApp = `import { createElement, useState } from "react";
import { createRoot } from "react-dom/client";
import { OtelTraceDetail } from "clicky-ui/data";
function App() {
  const [selectedSpanId, onSelectSpan] = useState();
  return createElement(OtelTraceDetail, { trace: window.__TRACE__, onSelectSpan, ...(selectedSpanId ? { selectedSpanId } : {}) });
}
createRoot(document.getElementById("app")).render(createElement(App));
`

// interactivePage is the trace view as a page of its own. The file holds the
// trace; the view is fetched from public CDNs when it is opened.
func (d Detail) interactivePage() (string, error) {
	const react = "https://esm.sh/react@18.3.1"
	const reactDOM = "https://esm.sh/react-dom@18.3.1"
	imports, err := json.Marshal(map[string]any{"imports": map[string]string{
		"react": react, "react/jsx-runtime": react + "/jsx-runtime", "react-dom": reactDOM + "?external=react", "react-dom/client": reactDOM + "/client?external=react",
		"clicky-ui/data": "https://esm.sh/" + publicUI + "/data?external=react,react-dom&exports=OtelTraceDetail",
	}})
	if err != nil {
		return "", err
	}
	page, err := htmlapp.Render(htmlapp.Options{
		Title: d.Summary.Operation, Global: "__TRACE__", Data: d, ImportMap: imports, JS: []byte(interactiveApp),
		CSS: []byte(`@import url("https://cdn.jsdelivr.net/npm/` + publicUI + `/dist/styles.css"); #app { padding: 1rem; }`),
	})
	return string(page), err
}
