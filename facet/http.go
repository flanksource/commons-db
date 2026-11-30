package facet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"time"

	commonshttp "github.com/flanksource/commons/http"
)

// clientTimeoutGrace is how much longer the HTTP client waits than the render
// timeout it asked the server for, so a server that is about to answer is not
// cut off by its own client.
const clientTimeoutGrace = 30 * time.Second

// RenderHTTP renders through a facet server. The template directory is archived
// and sent with the request, so the server needs no prior knowledge of it.
// Request.Timeout wins over Server.Timeout.
func RenderHTTP(ctx context.Context, server Server, req Request) ([]byte, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	if server.BaseURL == "" {
		return nil, fmt.Errorf("facet: server base url is required")
	}
	if req.Runtime != "" {
		return nil, fmt.Errorf("facet: runtime %q cannot be selected over HTTP; the server has no named runtimes", req.Runtime)
	}
	if req.Timeout <= 0 {
		req.Timeout = server.Timeout
	}

	options, err := serverOptions(server, req)
	if err != nil {
		return nil, err
	}
	archive, err := buildArchive(req.SrcDir)
	if err != nil {
		return nil, fmt.Errorf("build template archive: %w", err)
	}
	body, contentType, err := renderRequest(archive, req.Data, options)
	if err != nil {
		return nil, err
	}

	client := httpClient(server, req.Timeout)
	response, err := client.R(ctx).Header("Content-Type", contentType).Post("/render", body)
	if err != nil {
		return nil, fmt.Errorf("facet render request failed: %w", err)
	}
	if !response.IsOK() {
		detail, _ := response.AsString()
		return nil, fmt.Errorf("facet render failed (status %d): %s", response.StatusCode, detail)
	}

	// HTML comes back as the body; every binary format comes back as a pointer
	// to a stored result that has to be fetched separately.
	if req.Format == "html" {
		return io.ReadAll(response.Body)
	}
	return fetchResult(ctx, client, response)
}

func httpClient(server Server, timeout time.Duration) *commonshttp.Client {
	client := commonshttp.NewClient().BaseURL(server.BaseURL)
	if timeout > 0 {
		client = client.Timeout(timeout + clientTimeoutGrace)
	} else {
		// The facet server bounds the render itself, so the client must not
		// give up first — its own default is two minutes.
		client = client.Timeout(0)
	}
	if server.Token != "" {
		client = client.Header("X-API-Key", server.Token)
	}
	return client
}

// serverOptions builds the options JSON object: the fields this package owns,
// merged with the caller's Options, which may not override them.
func serverOptions(server Server, req Request) (map[string]any, error) {
	options := map[string]any{"format": req.Format, "entryFile": req.Entry}
	if server.TimestampURL != "" {
		options["timestampUrl"] = server.TimestampURL
	}
	if req.Timeout > 0 {
		options["timeout"] = req.Timeout.Milliseconds()
	}
	for key, value := range req.Options {
		switch key {
		case "format", "entryFile", "timestampUrl", "timeout":
			return nil, fmt.Errorf("facet: option %q is set from the request and server, not Options", key)
		}
		options[key] = value
	}
	return options, nil
}

func fetchResult(ctx context.Context, client *commonshttp.Client, response *commonshttp.Response) ([]byte, error) {
	payload, err := response.AsJSON()
	if err != nil {
		return nil, fmt.Errorf("parse facet render response: %w", err)
	}
	location, _ := payload["url"].(string)
	if location == "" {
		return nil, fmt.Errorf("facet render response carried no result url")
	}

	result, err := client.R(ctx).Get(location)
	if err != nil {
		return nil, fmt.Errorf("fetch rendered result: %w", err)
	}
	if !result.IsOK() {
		detail, _ := result.AsString()
		return nil, fmt.Errorf("fetching rendered result failed (status %d): %s", result.StatusCode, detail)
	}
	return io.ReadAll(result.Body)
}

// renderRequest builds the multipart body facet's /render endpoint expects:
// the template archive, the data the template is called with, and the options.
func renderRequest(archive []byte, data any, options map[string]any) (io.Reader, string, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, "", fmt.Errorf("marshal render data: %w", err)
	}
	encodedOptions, err := json.Marshal(options)
	if err != nil {
		return nil, "", fmt.Errorf("marshal render options: %w", err)
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	field, err := writer.CreateFormFile("archive", "report.tar.gz")
	if err != nil {
		return nil, "", fmt.Errorf("create archive field: %w", err)
	}
	if _, err := field.Write(archive); err != nil {
		return nil, "", fmt.Errorf("write archive field: %w", err)
	}
	if err := writer.WriteField("data", string(encoded)); err != nil {
		return nil, "", fmt.Errorf("write data field: %w", err)
	}
	if err := writer.WriteField("options", string(encodedOptions)); err != nil {
		return nil, "", fmt.Errorf("write options field: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("close multipart writer: %w", err)
	}
	return &body, writer.FormDataContentType(), nil
}
