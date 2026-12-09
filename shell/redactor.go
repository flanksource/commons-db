package shell

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

const redactedValue = "[REDACTED]"

type redactingWriter struct {
	destination io.Writer
	secrets     [][]byte
	pending     []byte
}

type redactingReadCloser struct {
	source      io.ReadCloser
	redactor    *redactingWriter
	output      bytes.Buffer
	terminalErr error
}

func newRedactingWriter(destination io.Writer, values []string) *redactingWriter {
	writer := &redactingWriter{destination: destination}
	for _, value := range uniqueValues(values) {
		writer.secrets = append(writer.secrets, []byte(value))
	}
	return writer
}

func newRedactingReadCloser(source io.ReadCloser, values []string) io.ReadCloser {
	reader := &redactingReadCloser{source: source}
	reader.redactor = newRedactingWriter(&reader.output, values)
	return reader
}

func (r *redactingReadCloser) Read(output []byte) (int, error) {
	for r.output.Len() == 0 && r.terminalErr == nil {
		buffer := make([]byte, 32*1024)
		read, readErr := r.source.Read(buffer)
		if read > 0 {
			_, _ = r.redactor.Write(buffer[:read])
		}
		if readErr != nil {
			r.terminalErr = readErr
			if closeErr := r.redactor.Close(); closeErr != nil {
				r.terminalErr = fmt.Errorf("redact artifact: %w", closeErr)
			}
		}
	}
	if r.output.Len() > 0 {
		return r.output.Read(output)
	}
	return 0, r.terminalErr
}

func (r *redactingReadCloser) Close() error {
	return r.source.Close()
}

func (w *redactingWriter) Write(input []byte) (int, error) {
	if len(w.secrets) == 0 {
		return w.destination.Write(input)
	}
	data := input
	if len(w.pending) > 0 {
		data = append(w.pending, input...)
	}
	return len(input), w.flush(data, false)
}

func (w *redactingWriter) Close() error {
	return w.flush(w.pending, true)
}

func (w *redactingWriter) flush(data []byte, final bool) error {
	var output []byte
	start, end := 0, 0
	for end < len(data) {
		matched, partial := w.match(data[end:], final)
		if partial {
			break
		}
		if matched == 0 {
			end++
			continue
		}
		output = append(output, data[start:end]...)
		output = append(output, redactedValue...)
		end += matched
		start = end
	}
	if start == 0 {
		output = data[:end]
	} else {
		output = append(output, data[start:end]...)
	}
	var err error
	if len(output) > 0 {
		var written int
		written, err = w.destination.Write(output)
		if err == nil && written < len(output) {
			err = io.ErrShortWrite
		}
	}
	w.pending = append(w.pending[:0], data[end:]...)
	return err
}

func (w *redactingWriter) match(data []byte, final bool) (int, bool) {
	for _, secret := range w.secrets {
		if bytes.HasPrefix(data, secret) {
			return len(secret), false
		}
		// A longer match can still take precedence over a shorter value.
		if !final && bytes.HasPrefix(secret, data) {
			return 0, true
		}
	}
	return 0, false
}

func closeRedactors(writers ...io.Writer) error {
	var errs []error
	for _, writer := range writers {
		if closer, ok := writer.(*redactingWriter); ok {
			if err := closer.Close(); err != nil {
				errs = append(errs, fmt.Errorf("flush redacted output: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

func redactText(value string, secrets []string) string {
	secrets = uniqueValues(secrets)
	if len(secrets) == 0 {
		return value
	}
	replacements := make([]string, 0, len(secrets)*2)
	for _, secret := range secrets {
		replacements = append(replacements, secret, redactedValue)
	}
	return strings.NewReplacer(replacements...).Replace(value)
}

func uniqueValues(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || value == redactedValue {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Slice(result, func(i, j int) bool { return len(result[i]) > len(result[j]) })
	return result
}
