package curl

import (
	"encoding/json"
	"reflect"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.yaml.in/yaml/v3"
)

func ptr[T any](v T) *T { return &v }

var _ = Describe("catalog coverage", func() {
	It("maps every transfer flag to a tagged field and a protocol", func() {
		seen := map[string]bool{}
		req := reflect.TypeFor[Request]()
		for i := 0; i < req.NumField(); i++ {
			field := req.Field(i)
			if field.Type.Kind() != reflect.Pointer {
				continue
			}
			for j := 0; j < field.Type.Elem().NumField(); j++ {
				opt := field.Type.Elem().Field(j)
				name := opt.Tag.Get("curl")
				Expect(seen).NotTo(HaveKey(name))
				seen[name] = true
				Expect(byName[name].Field).To(Equal(strings.Split(opt.Tag.Get("json"), ",")[0]), name)
				Expect(opt.Tag.Get("yaml")).To(Equal(opt.Tag.Get("json")))
				Expect(opt.Tag.Get("help")).NotTo(BeEmpty())
			}
		}
		Expect(byName).To(HaveLen(278))
		for _, o := range Catalog() {
			if o.Group == "process" || o.Group == "execution" || o.Group == "request" {
				continue
			}
			Expect(seen).To(HaveKey(o.Name))
			applicable := false
			for _, p := range Protocols() {
				applicable = applicable || o.Supports(string(p))
			}
			Expect(applicable).To(BeTrue(), o.Name)
		}
	})
	It("round trips explicit false and zero using the same keys", func() {
		raw := []byte(`{"url":"https://example.test","tls":{"insecureSkipVerify":false},"retry":{"retry":0},"transfer":{"header":["X-Test: ok"]}}`)
		var req Request
		Expect(json.Unmarshal(raw, &req)).To(Succeed())
		encoded, err := yaml.Marshal(req)
		Expect(err).NotTo(HaveOccurred())
		var again Request
		Expect(yaml.Unmarshal(encoded, &again)).To(Succeed())
		Expect(json.Marshal(again)).To(MatchJSON(raw))
	})
	It("reads Windows line endings and filters unavailable builds and features", func() {
		caps, err := parseCapabilities("curl 8.7.1 (windows)\r\nProtocols: http https\r\nFeatures: SSL HTTP2\r\n", "    --http3\r\n    --http2\r\n -k, --insecure\r\n    --url\r\n")
		Expect(err).NotTo(HaveOccurred())
		schema, err := schema(ProtocolHTTPS, &caps, false)
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(schema)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"http2":`))
		Expect(string(data)).NotTo(ContainSubstring(`"http3":`))
		Expect(string(data)).To(ContainSubstring(`"insecureSkipVerify"`))
	})
})

var _ = Describe("configuration validation", func() {
	var caps Capabilities
	var client Client
	BeforeEach(func() {
		caps = Capabilities{Version: "8.24.0", Protocols: Protocols(), Features: []string{"SSL", "HTTP2", "HTTP3"}}
		for _, o := range options {
			caps.Flags = append(caps.Flags, o.Name)
		}
	})
	It("overrides defaults and keeps credentials out of argv", func() {
		client.options = Options{Executable: "curl", Timeout: "1m", TLS: &TLSOptions{InsecureSkipVerify: ptr(true)}}
		r := Request{URL: "https://example.test", Username: "tester", Password: "opaque\"\\value", Timeout: "250ms", TLS: &TLSOptions{InsecureSkipVerify: ptr(false)}}
		cfg, err := client.config(r, "http https", caps)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg).To(ContainSubstring("no-insecure\nmax-time = \"0.25\""))
		Expect(cfg).To(ContainSubstring(`user = "tester:opaque\"\\value"`))
		cmd, err := client.command(GinkgoT().Context(), r, cfg, ".")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Join(cmd.Args, " ")).NotTo(ContainSubstring("opaque"))
	})
	DescribeTable("rejects unsafe or conflicting request options", func(r Request) {
		_, err := client.config(r, "", caps)
		Expect(err).To(HaveOccurred())
	},
		Entry("implicit scheme", Request{URL: "example.test"}),
		Entry("control in URL fragment", Request{URL: "https://example.test/#part\ninvalid"}),
		Entry("file protocol", Request{URL: "file:///private"}),
		Entry("embedded credentials", Request{URL: "https://tester:secret@example.test"}),
		Entry("injected config", Request{URL: "https://example.test", Headers: map[string]string{"X-Test": "x\noutput=bad"}}),
		Entry("file header", Request{URL: "https://example.test", Transfer: &TransferOptions{Header: []string{"@private"}}}),
		Entry("file form", Request{URL: "https://example.test", Transfer: &TransferOptions{Form: []string{"name=@private"}}}),
		Entry("redirect credential forwarding", Request{URL: "https://example.test", Auth: &AuthOptions{LocationTrusted: ptr(true)}}),
		Entry("incompatible raw data and multipart", Request{URL: "https://example.test", HTTP: &HTTPOptions{DataRaw: []string{"body"}}, Transfer: &TransferOptions{FormString: []string{"name=field"}}}),
		Entry("conflicting IP modes", Request{URL: "https://example.test", DNS: &DNSOptions{Ipv4: ptr(true), Ipv6: ptr(true)}}),
		Entry("incompatible field", Request{URL: "ftp://example.test", HTTP: &HTTPOptions{HTTP2: ptr(true)}}),
		Entry("unknown enum", Request{URL: "ftp://example.test", Method: "invalid"}),
	)
})
