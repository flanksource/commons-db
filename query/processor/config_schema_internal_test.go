package processor

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("configSchema", func() {
	It("panics when the schema names a key the config struct does not decode", func() {
		declared := map[string]any{"format": stringField("Format", "", 0), "colum": stringField("Column", "", 1)}

		Expect(func() { configSchema(LogParseConfig{}, "", "", declared) }).To(
			PanicWith("processor.LogParseConfig config schema declares [colum format] but the struct decodes [column format]"))
	})
})
