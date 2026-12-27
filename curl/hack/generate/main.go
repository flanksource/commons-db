// Command generate imports curl's pinned, licensed option reference.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons-db/curl/internal/catalog"
)

const tag = "curl-8_24_0"
const digest = "889729e3d720d3d50aecc11a7f28ad9a84d7eb32fa548e78f212640ac47f4932"

func must[T any](v T, e error) T {
	if e != nil {
		log.Fatal(e)
	}
	return v
}

func source(file string) []byte {
	if file != "" {
		return must(os.ReadFile(file))
	}
	client := http.Client{Timeout: time.Minute}
	res := must(client.Get("https://codeload.github.com/curl/curl/tar.gz/refs/tags/" + tag))
	defer res.Body.Close()
	if res.StatusCode != 200 {
		log.Fatal(res.Status)
	}
	return must(io.ReadAll(io.LimitReader(res.Body, 32<<20)))
}

func main() {
	check := flag.Bool("check", false, "verify generated files")
	file := flag.String("archive", "", "local pinned source archive")
	flag.Parse()
	write := func(name string, data []byte) {
		if *check {
			if !bytes.Equal(must(os.ReadFile(name)), data) {
				log.Fatal("stale ", name)
			}
			return
		}
		if err := os.WriteFile(name, data, 0644); err != nil {
			log.Fatal(err)
		}
	}
	src := source(*file)
	if fmt.Sprintf("%x", sha256.Sum256(src)) != digest {
		log.Fatal("unexpected archive checksum")
	}
	tr := tar.NewReader(must(gzip.NewReader(bytes.NewReader(src))))
	var opts []catalog.Option
	var protocols []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
		if h.Name == "curl-"+tag+"/COPYING" {
			write("COPYING.curl", must(io.ReadAll(tr)))
		}
		if h.Name == "curl-"+tag+"/lib/version.c" {
			_, section, _ := strings.Cut(string(must(io.ReadAll(tr))), "supported_protocols[] = {")
			section, _, _ = strings.Cut(section, "NULL")
			for _, line := range strings.Split(section, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "\"") {
					protocols = append(protocols, strings.Trim(line, " \",\r"))
				}
			}
		}
		if !strings.Contains(h.Name, "/docs/cmdline-opts/") || path.Ext(h.Name) != ".md" {
			continue
		}
		doc := string(must(io.ReadAll(tr)))
		if !strings.Contains(doc, "\nLong: ") {
			continue
		}
		opts = append(opts, parse(doc))
	}
	slices.SortFunc(opts, func(a, b catalog.Option) int { return strings.Compare(a.Name, b.Name) })
	if len(opts) != 278 {
		log.Fatal("unexpected option count ", len(opts))
	}
	var data bytes.Buffer
	data.WriteString("[\n")
	for i, o := range opts {
		if i > 0 {
			data.WriteString(",\n")
		}
		data.Write(must(json.Marshal(o)))
	}
	data.WriteString("\n]\n")
	write("catalog.json", data.Bytes())
	write("options_gen.go", must(format.Source(options(opts))))
	if len(protocols) != 25 {
		log.Fatalf("unexpected protocol list: %v", protocols)
	}
	// IPFS gateways are CLI-only. Earlier releases also include SMB and RTMP.
	protocols = append(protocols, strings.Fields("ipfs ipns smb smbs rtmp rtmpe rtmps rtmpt rtmpte rtmpts")...)
	slices.Sort(protocols)
	write("clients_gen.go", must(format.Source(clients(protocols))))
}

func parse(doc string) catalog.Option {
	front, body, ok := strings.Cut(doc, "\n---\n")
	if !ok {
		log.Fatal("missing frontmatter")
	}
	values := map[string]string{}
	lists := map[string][]string{}
	key := ""
	for _, line := range strings.Split(front, "\n") {
		if v, ok := strings.CutPrefix(line, "  - "); ok {
			lists[key] = append(lists[key], v)
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if ok {
			key = k
			values[k] = strings.TrimSpace(v)
		}
	}
	_, body, _ = strings.Cut(strings.TrimSpace(body), "\n")
	summary, _, _ := strings.Cut(strings.TrimSpace(body), "\n\n")
	o := catalog.Option{Name: values["Long"], Help: values["Help"], Description: strings.Join(strings.Fields(summary), " "), Category: values["Category"], Protocols: values["Protocols"], Added: values["Added"], Multi: values["Multi"], Argument: values["Arg"], Requires: values["Requires"], Mutex: values["Mutexed"], Examples: lists["Example"], Related: lists["See-also"]}
	if o.Name == "" || o.Help == "" {
		log.Fatal("invalid option ", o.Name)
	}
	switch o.Name {
	case "ftp-method", "tls-max", "delegation":
		for _, part := range strings.Split(body, "\n## ")[1:] {
			value, desc, _ := strings.Cut(part, "\n")
			desc, _, _ = strings.Cut(desc, "\n\n")
			o.Enum = append(o.Enum, value)
			o.EnumDescriptions = append(o.EnumDescriptions, strings.Join(strings.Fields(desc), " "))
		}
		o.Default = o.Enum[0]
	case "ftp-ssl-ccc-mode":
		o.Enum = []string{"active", "passive"}
		o.Default = "passive"
	case "httpsig-algo":
		o.Enum = []string{"ed25519", "hmac-sha256"}
	case "cert-type", "proxy-cert-type":
		o.Enum = []string{"PEM", "DER", "P12", "ENG", "PROV"}
	case "key-type", "proxy-key-type":
		o.Enum = []string{"PEM", "DER", "ENG", "PROV"}
	case "krb":
		o.Enum = []string{"clear", "safe", "confidential", "private"}
	case "tlsauthtype", "proxy-tlsauthtype":
		o.Enum = []string{"SRP"}
	}
	classify(&o)
	return o
}
