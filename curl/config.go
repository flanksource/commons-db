package curl

import (
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type flags map[string][]string

func (f flags) collect(v reflect.Value) {
	for i := 0; i < v.NumField(); i++ {
		value := v.Field(i)
		if value.IsZero() {
			continue
		}
		name := v.Type().Field(i).Tag.Get("curl")
		if name == "" {
			if value.Kind() == reflect.Pointer && value.Elem().Kind() == reflect.Struct {
				f.collect(value.Elem())
			}
			continue
		}
		if value.Kind() == reflect.Slice {
			f[name] = value.Interface().([]string)
			continue
		}
		f[name] = []string{fmt.Sprint(reflect.Indirect(value).Interface())}
	}
}

var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9a-zA-Z-]+$")

func (f flags) request(r Request, p Protocol) error {
	f.collect(reflect.ValueOf(r))
	if r.Timeout != "" {
		f["max-time"] = []string{r.Timeout}
	}
	if r.PrivateKey != "" {
		f["key"] = []string{r.PrivateKey}
	}
	if r.Password != "" && r.Username == "" {
		return fmt.Errorf("password requires username")
	}
	if strings.Contains(r.Username, ":") {
		return fmt.Errorf("invalid username")
	}
	if r.Username != "" {
		f["user"] = []string{r.Username + ":" + r.Password}
	}
	if r.FTPCommand != "" {
		if p != ProtocolFTP && p != ProtocolFTPS {
			return fmt.Errorf("ftpCommand requires FTP")
		}
		f["request"] = []string{r.FTPCommand}
	}
	if r.Method != "" {
		switch {
		case p == ProtocolFTP || p == ProtocolFTPS:
			f["ftp-method"] = []string{r.Method}
		case r.Method == HEAD && (p == ProtocolHTTP || p == ProtocolHTTPS):
			f["head"] = []string{"true"}
		default:
			f["request"] = []string{r.Method}
		}
	}
	headers := slices.Clone(f["header"])
	for _, key := range slices.Sorted(maps.Keys(r.Headers)) {
		if !headerName.MatchString(key) {
			return fmt.Errorf("invalid header name")
		}
		headers = append(headers, key+": "+r.Headers[key])
	}
	if len(headers) > 0 {
		f["header"] = headers
	}
	if r.Body != "" && r.Upload != nil {
		return fmt.Errorf("body conflicts with upload")
	}
	if r.Body != "" || r.Upload != nil {
		for _, k := range strings.Fields("data data-ascii data-binary data-raw data-urlencode form form-string json upload-file") {
			if len(f[k]) > 0 {
				return fmt.Errorf("body or upload conflicts with --%s", k)
			}
		}
		if f.enabled("head") {
			return fmt.Errorf("cannot send body with HEAD")
		}
		if r.Body != "" && !byName["data"].Supports(string(p)) {
			return fmt.Errorf("body is not supported for %s, use Upload", p)
		}
	}
	return nil
}

func (f flags) enabled(name string) bool {
	return len(f[name]) > 0 && (byName[name].Kind != "boolean" || f[name][0] == "true")
}

func (c *Client) config(r Request, family string, v Capabilities) (string, error) {
	if strings.IndexFunc(r.URL, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("control character in URL")
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.User != nil || !strings.HasPrefix(r.URL, u.Scheme+"://") || u.Scheme != "file" && u.Host == "" {
		return "", fmt.Errorf("expected an absolute URL without embedded credentials")
	}
	p := Protocol(u.Scheme)
	if !slices.Contains(Protocols(), p) || family != "" && !slices.Contains(strings.Fields(family), u.Scheme) {
		return "", fmt.Errorf("unexpected protocol %q for %s", p, family)
	}
	if !slices.Contains(v.Protocols, p) {
		return "", fmt.Errorf("curl %s does not support %s", v.Version, p)
	}
	if p == ProtocolFILE && !c.options.AllowLocalFiles {
		return "", fmt.Errorf("file requires AllowLocalFiles")
	}
	f := flags{}
	f.collect(reflect.ValueOf(c.options))
	if err := f.request(r, p); err != nil {
		return "", err
	}
	if err := f.validate(c.options); err != nil {
		return "", err
	}
	return f.render(r, v, p, c.options.AllowLocalFiles)
}

func (f flags) validate(opts Options) error {
	if f.enabled("location-trusted") && !opts.AllowCredentialForwarding {
		return fmt.Errorf("--location-trusted requires AllowCredentialForwarding")
	}
	for _, data := range strings.Fields("data data-binary data-ascii data-raw data-urlencode json") {
		if !f.enabled(data) {
			continue
		}
		for _, other := range strings.Fields("form form-string head upload-file") {
			if f.enabled(other) {
				return fmt.Errorf("--%s conflicts with --%s", data, other)
			}
		}
	}
	return nil
}

func (f flags) render(r Request, v Capabilities, p Protocol, files bool) (string, error) {
	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(f)) {
		o := byName[name]
		if !o.Supports(string(p)) {
			return "", fmt.Errorf("--%s is unavailable for %s", name, p)
		}
		if !v.supports(o) {
			requirement := ""
			if o.Requires != "" {
				requirement = ", requires " + o.Requires
			}
			return "", fmt.Errorf("curl %s does not support --%s (introduced %s%s)", v.Version, name, o.Added, requirement)
		}
		if f.enabled(name) {
			for _, other := range strings.Fields(o.Mutex) {
				if f.enabled(other) {
					return "", fmt.Errorf("--%s conflicts with --%s", name, other)
				}
			}
		}
		for _, raw := range f[name] {
			line, err := optionLine(o, raw, files)
			if err != nil {
				return "", fmt.Errorf("--%s: %w", name, err)
			}
			out.WriteString(line)
		}
	}
	if r.Body != "" {
		out.WriteString("data-binary = \"@-\"\n")
	}
	if r.Upload != nil {
		out.WriteString("upload-file = \"-\"\n")
	}
	out.WriteString("url = " + quote(r.URL) + "\n")
	return out.String(), nil
}

func quote(v string) string {
	return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\t", "\\t").Replace(v) + "\""
}

func optionLine(o Option, value string, files bool) (string, error) {
	if strings.ContainsAny(value, "\r\n\x00") {
		return "", fmt.Errorf("invalid control character")
	}
	if !files && local(o, value) {
		return "", fmt.Errorf("local access requires AllowLocalFiles")
	}
	if len(o.Enum) > 0 && !slices.Contains(o.Enum, value) {
		return "", fmt.Errorf("expected one of %v", o.Enum)
	}
	switch o.Kind {
	case "duration":
		d, err := time.ParseDuration(value)
		if err != nil || d < 0 {
			return "", fmt.Errorf("expected nonnegative Go duration")
		}
		value = strconv.FormatFloat(d.Seconds(), 'f', -1, 64)
	case "integer":
		if strings.HasPrefix(value, "-") && !(o.Name == "max-redirs" && value == "-1") {
			return "", fmt.Errorf("expected nonnegative integer")
		}
	case "boolean":
		if value == "true" {
			return o.Name + "\n", nil
		}
		if o.Multi == "mutex" {
			return "", nil
		}
		if strings.HasPrefix(o.Name, "no-") {
			return strings.TrimPrefix(o.Name, "no-") + "\n", nil
		}
		return "no-" + o.Name + "\n", nil
	}
	return o.Name + " = " + quote(value) + "\n", nil
}

func local(o Option, v string) bool {
	switch o.Name {
	case "header", "proxy-header", "data", "data-ascii", "data-binary", "json":
		return strings.HasPrefix(v, "@")
	case "data-urlencode", "url-query":
		return strings.Contains(v, "@") && !strings.Contains(strings.SplitN(v, "@", 2)[0], "=")
	case "form":
		return strings.ContainsAny(v, "@<") || strings.Contains(strings.ToLower(v), "headers=")
	case "cookie":
		return !strings.Contains(v, "=")
	case "time-cond", "engine", "ech":
		return true
	case "pinnedpubkey", "proxy-pinnedpubkey":
		return !strings.HasPrefix(v, "sha256//")
	}
	return o.File
}
