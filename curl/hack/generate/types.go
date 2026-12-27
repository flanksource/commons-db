package main

import (
	"bytes"
	"fmt"
	"github.com/flanksource/commons-db/curl/internal/catalog"
	"slices"
	"strconv"
	"strings"
)

func has(list, name string) bool { return slices.Contains(strings.Fields(list), name) }
func classify(o *catalog.Option) {
	n := o.Name
	switch {
	case has("config disable dump-ca-embed fail-early help libcurl manual next parallel parallel-immediate parallel-max parallel-max-host rate variable version", n):
		o.Group = "process"
		return
	case has("create-dirs dump-header globoff no-clobber no-progress-meter out-null output output-dir progress-bar proto proto-default proto-redir remote-header-name remote-name remote-name-all remote-time remove-on-error show-error show-headers silent skip-existing stderr styled-output write-out xattr", n):
		o.Group = "execution"
		return
	case has("url user key max-time request ftp-method", n):
		o.Group = "request"
	case has("anyauth digest", n):
		o.Group = "auth"
	case has(o.Category, "proxy") || strings.HasPrefix(n, "proxy"):
		o.Group = "proxy"
	case has(o.Category, "tls"):
		o.Group = "tls"
	case has(o.Category, "auth"):
		o.Group = "auth"
	case has(o.Category, "dns"):
		o.Group = "dns"
	case strings.HasPrefix(n, "retry"):
		o.Group = "retry"
	case has(o.Category, "verbose"):
		o.Group = "diagnostics"
	case has(o.Category, "connection"):
		o.Group = "connection"
	case has(o.Category, "ssh"):
		o.Group = "ssh"
	case o.Protocols == "FTP":
		o.Group = "ftp"
	case o.Protocols == "SMTP":
		o.Group = "smtp"
	case o.Protocols == "HTTP" || o.Protocols == "HTTPS":
		o.Group = "http"
	default:
		o.Group = "transfer"
	}
	o.Secret = has("user proxy-user oauth2-bearer pass proxy-pass tlspassword proxy-tlspassword cert proxy-cert cookie ftp-account httpsig-key key proxy-key", n)
	o.File = has("alt-svc cacert capath cert cookie-jar crlfile egd-file etag-compare etag-save hsts httpsig-key key knownhosts netrc netrc-file netrc-optional pinnedpubkey proxy-cacert proxy-capath proxy-cert proxy-crlfile proxy-key proxy-pinnedpubkey pubkey random-file ssl-sessions trace trace-ascii unix-socket abstract-unix-socket upload-file engine ech time-cond", n)
	o.Field = camel(n, false)
	o.Kind = "string"
	switch {
	case n == "max-time":
		o.Field = "timeout"
		o.Kind = "duration"
	case n == "connect-timeout" || n == "expect100-timeout":
		o.Kind = "duration"
	case n == "insecure":
		o.Field = "insecureSkipVerify"
		o.Kind = "boolean"
	case n == "key":
		o.Field = "privateKey"
	case n == "request" || n == "ftp-method":
		o.Field = "method"
	case o.Argument == "":
		o.Kind = "boolean"
	case o.Multi == "append":
		o.Kind = "array"
	case has("<num> <integer> <ms> <priority>", o.Argument) || has("retry-delay retry-max-time speed-time keepalive-time keepalive-cnt max-redirs", n):
		o.Kind = "integer"
	}
}

func camel(s string, export bool) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '.' })
	for i, w := range words {
		if i == 0 && !export {
			continue
		}
		if has("http https ftp ssh ssl tls dns smtp url ip tcp ca sasl json tftp imap ntlm tlsv1 http2 http3 http0 http1 oauth2", w) {
			words[i] = strings.ToUpper(w)
		} else {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, "")
}

const header = "// Code generated from curl-8_24_0 docs/cmdline-opts. See COPYING.curl. DO NOT EDIT.\npackage curl\n"

func options(opts []catalog.Option) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	b.WriteString("import \"io\"\n")
	groups := []string{}
	for _, o := range opts {
		if len(o.Enum) > 0 && o.Group != "request" {
			name := camel(o.Name, true)
			fmt.Fprintf(&b, "type %s string\nconst (\n", name)
			for _, value := range o.Enum {
				fmt.Fprintf(&b, "%s%s %s=%q\n", name, camel(value, true), name, value)
			}
			b.WriteString(")\n")
		}
		if o.Field == "" || o.Group == "request" || slices.Contains(groups, o.Group) {
			continue
		}
		groups = append(groups, o.Group)
	}
	slices.Sort(groups)
	var fields bytes.Buffer
	for _, g := range groups {
		name := camel(g, true)
		fmt.Fprintf(&fields, "%s *%sOptions `json:\"%s,omitempty\" yaml:\"%s,omitempty\"`\n", name, name, g, g)
		fmt.Fprintf(&b, "type %sOptions struct {\n", name)
		for _, o := range opts {
			if o.Group != g {
				continue
			}
			typ := map[string]string{"string": "string", "duration": "string", "boolean": "*bool", "integer": "*int", "array": "[]string"}[o.Kind]
			field := camel(o.Name, true)
			if o.Name == "insecure" {
				field = "InsecureSkipVerify"
			}
			tags := ""
			if len(o.Enum) > 0 {
				typ = field
				tags = " enum:" + strconv.Quote(strings.Join(o.Enum, ","))
			}
			if o.Default != "" {
				tags += " default:" + strconv.Quote(o.Default)
			}
			fmt.Fprintf(&b, "%s %s `json:%q yaml:%q curl:%q help:%q%s`\n", field, typ, o.Field+",omitempty", o.Field+",omitempty", o.Name, strings.ReplaceAll(o.Help, "`", "'"), tags)
		}
		b.WriteString("}\n")
	}
	fmt.Fprintf(&b, "type Options struct {Executable string `json:\"-\" yaml:\"-\"`\nAllowLocalFiles bool `json:\"-\" yaml:\"-\"`\nAllowCredentialForwarding bool `json:\"-\" yaml:\"-\"`\nMaxBodyBytes int64 `json:\"-\" yaml:\"-\"`\nTimeout string `json:\"timeout,omitempty\" yaml:\"timeout,omitempty\" curl:\"max-time\"`\n%s}\n", fields.String())
	b.WriteString("type Request struct {\n")
	help := map[string]string{"url": "Target URL", "method": "Request method or FTP directory traversal method", "username": "Username", "password": "Password", "private-key": "Private key file", "timeout": "Maximum transfer duration", "headers": "Request headers", "body": "Request body", "ftp-command": "Custom FTP command"}
	for _, f := range []string{"url", "method", "ftp-command", "username", "password", "private-key", "timeout", "headers", "body"} {
		key := camel(f, false)
		typ := "string"
		if f == "headers" {
			typ = "map[string]string"
		}
		suffix := ",omitempty"
		if f == "url" {
			suffix = ""
		}
		fmt.Fprintf(&b, "%s %s `json:%q yaml:%q help:%q`\n", camel(f, true), typ, key+suffix, key+suffix, help[f])
	}
	b.WriteString("Upload io.Reader `json:\"-\" yaml:\"-\"`\nOutput io.Writer `json:\"-\" yaml:\"-\"`\n")
	b.Write(fields.Bytes())
	b.WriteString("}\n")
	return b.Bytes()
}

func clients(protocols []string) []byte {
	var b bytes.Buffer
	b.WriteString(header + "import \"context\"\nconst (\n")
	families := map[string]string{"https": "http", "ftps": "ftp", "smtps": "smtp", "imaps": "imap", "ldaps": "ldap", "pop3s": "pop3", "smbs": "smb", "gophers": "gopher", "mqtts": "mqtt", "wss": "ws"}
	fmt.Fprintf(&b, "schemes=%q\n", strings.Join(protocols, " "))
	for _, p := range protocols {
		fmt.Fprintf(&b, "Protocol%s Protocol=%q\n", strings.ToUpper(p), p)
	}
	b.WriteString(")\n")
	for _, p := range protocols {
		name := strings.ToUpper(p)
		schemes := p
		if families[p+"s"] == p {
			schemes += " " + p + "s"
		}
		fmt.Fprintf(&b, "type %[1]sRequest Request\nfunc(c *Client) %[1]s(ctx context.Context,r %[1]sRequest)(*Response,error){return c.execute(ctx,Request(r),%[2]q)}\n", name, schemes)
	}
	return b.Bytes()
}
