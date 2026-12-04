package jira

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
)

// Attachments is the raw attachment array of an issue.
func (c *Client) Attachments(ctx context.Context, key string) (json.RawMessage, error) {
	if key == "" {
		return nil, fmt.Errorf("jira issue key is required")
	}
	var issue struct {
		Fields struct {
			Attachments json.RawMessage `json:"attachment"`
		} `json:"fields"`
	}
	err := c.JSON(ctx, RequestOptions{Path: "/issue/" + url.PathEscape(key), Query: url.Values{"fields": {"attachment"}}}, &issue)
	if err != nil {
		return nil, err
	}
	if len(issue.Fields.Attachments) == 0 || string(issue.Fields.Attachments) == "null" {
		return nil, fmt.Errorf("jira issue response has no attachment array")
	}
	return issue.Fields.Attachments, nil
}

// UploadAttachments attaches the files to an issue and returns the raw array of
// created attachments.
func (c *Client) UploadAttachments(ctx context.Context, key string, files []string) (json.RawMessage, error) {
	if key == "" || len(files) == 0 {
		return nil, fmt.Errorf("attachment upload requires an issue key and files")
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, path := range files {
		if err := addFormFile(writer, path); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err := c.JSON(ctx, RequestOptions{
		Method:  http.MethodPost,
		Path:    "/issue/" + url.PathEscape(key) + "/attachments",
		Body:    body.Bytes(),
		Headers: map[string]string{"Content-Type": writer.FormDataContentType(), "X-Atlassian-Token": "no-check"},
	}, &raw)
	return raw, err
}

func addFormFile(writer *multipart.Writer, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	part, err := writer.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return errors.Join(err, file.Close())
	}
	_, copyErr := io.Copy(part, file)
	return errors.Join(copyErr, file.Close())
}

// Download describes the content DownloadAttachment wrote.
type Download struct {
	SHA256 string
	ETag   string
	Size   int64
	// ContentLength is the size Jira announced, -1 when it did not.
	ContentLength int64
}

// OpenAttachment starts an attachment download. The caller streams and closes
// the response body, and reads its announced ContentLength for progress.
func (c *Client) OpenAttachment(ctx context.Context, id string) (*http.Response, error) {
	if id == "" {
		return nil, fmt.Errorf("jira attachment ID is required")
	}
	return c.Request(ctx, RequestOptions{Path: "/attachment/content/" + url.PathEscape(id), Query: url.Values{"redirect": {"false"}}})
}

// DownloadAttachment streams an attachment's content into w.
func (c *Client) DownloadAttachment(ctx context.Context, id string, w io.Writer) (Download, error) {
	if w == nil {
		return Download{}, fmt.Errorf("attachment download requires a writer")
	}
	response, err := c.OpenAttachment(ctx, id)
	if err != nil {
		return Download{}, err
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(w, hash), response.Body)
	if err := errors.Join(copyErr, response.Body.Close()); err != nil {
		return Download{}, err
	}
	return Download{
		SHA256: fmt.Sprintf("%x", hash.Sum(nil)), ETag: response.Header.Get("ETag"),
		Size: written, ContentLength: response.ContentLength,
	}, nil
}

// DeleteAttachment removes an attachment.
func (c *Client) DeleteAttachment(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("jira attachment ID is required")
	}
	return c.JSON(ctx, RequestOptions{Method: http.MethodDelete, Path: "/attachment/" + url.PathEscape(id)}, nil)
}
