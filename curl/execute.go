package curl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type boundedBuffer struct {
	bytes.Buffer
	limit int64
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if int64(b.Len()+len(p)) > b.limit {
		return 0, fmt.Errorf("curl output exceeds %d bytes", b.limit)
	}
	return b.Buffer.Write(p)
}

const marker = "\n__curl_stats__"

// Keep only protocol and numeric status. Verbose output can include credentials,
// signed URLs, server-supplied reason phrases and cookie values.
var statusLine = regexp.MustCompile(`(?m)^< HTTP/[0-9.]+ [0-9]{3}`)

func (c *Client) execute(ctx context.Context, r Request, family string) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v, err := c.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	config, err := c.config(r, family, v)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "curl-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cmd, err := c.command(ctx, r, config, dir)
	if err != nil {
		return nil, err
	}
	body := &boundedBuffer{limit: c.options.MaxBodyBytes}
	diagnostic := &boundedBuffer{limit: 8 << 20}
	cmd.Stdout = &bodyWriter{body}
	if r.Output != nil {
		cmd.Stdout = r.Output
	}
	cmd.Stderr = &bodyWriter{diagnostic}
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, err
	}
	resp := &Response{Body: io.NopCloser(bytes.NewReader(body.Bytes()))}
	if pos := bytes.LastIndex(diagnostic.Bytes(), []byte(marker)); pos >= 0 {
		resp.Diagnostics = strings.Join(statusLine.FindAllString(string(diagnostic.Bytes()[:pos]), -1), "\n")
		if err := json.Unmarshal(diagnostic.Bytes()[pos+len(marker):], &resp.Statistics); err != nil {
			return nil, fmt.Errorf("invalid curl transfer statistics: %w", err)
		}
	} else if exit == nil {
		return nil, fmt.Errorf("missing curl transfer statistics")
	}
	if exit != nil {
		return resp, &ExitError{Code: exit.ExitCode(), Protocol: Protocol(strings.SplitN(r.URL, ":", 2)[0])}
	}
	resp.Headers, err = readHeaders(filepath.Join(dir, "headers"))
	return resp, err
}

// Hide bytes.Buffer.ReadFrom so io.Copy cannot bypass the size check.
type bodyWriter struct{ io.Writer }

func (c *Client) command(ctx context.Context, r Request, config, dir string) (*exec.Cmd, error) {
	args := []string{"-q", "--silent", "--globoff", "--proto-redir", "=http,https", "--dump-header", filepath.Join(dir, "headers"), "--write-out", "%{stderr}" + marker + "%{json}", "--config"}
	var input io.Reader = strings.NewReader(config)
	source := "-"
	if r.Upload != nil || r.Body != "" {
		source = filepath.Join(dir, "request")
		if err := os.WriteFile(source, []byte(config), 0600); err != nil {
			return nil, err
		}
		input = r.Upload
		if r.Body != "" {
			input = strings.NewReader(r.Body)
		}
	}
	cmd := exec.CommandContext(ctx, c.options.Executable, append(args, source)...)
	cmd.Stdin = input
	return cmd, nil
}

func readHeaders(path string) (http.Header, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	br := bufio.NewReader(file)
	reader := textproto.NewReader(br)
	headers := http.Header{}
	for {
		line, err := reader.ReadLine()
		if errors.Is(err, io.EOF) {
			return headers, nil
		}
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(line, "HTTP/") || strings.HasPrefix(line, "RTSP/") {
			h, err := reader.ReadMIMEHeader()
			if err != nil {
				return nil, err
			}
			headers = http.Header(h)
		}
	}
}
