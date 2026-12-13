// Package compression wraps a byte stream in one of the formats record
// stores keep finished data in: gzip, zstd or a single-entry zip. Formats are
// told apart by their file suffix, so a file names how to read it back.
package compression

import (
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Format is a compression format.
type Format string

const (
	None Format = "none"
	Gzip Format = "gzip"
	Zstd Format = "zstd"
	Zip  Format = "zip"
)

// zipEntry is the name of the one entry a zip file holds.
const zipEntry = "data"

var (
	formats  = []Format{None, Gzip, Zstd, Zip}
	suffixes = map[Format]string{None: "", Gzip: ".gz", Zstd: ".zst", Zip: ".zip"}
)

// Formats are every format, None first.
func Formats() []Format { return slices.Clone(formats) }

// Parse is the format named name, or an error listing the formats there are.
func Parse(name string) (Format, error) {
	format := Format(strings.TrimSpace(name))
	if !slices.Contains(formats, format) {
		return "", fmt.Errorf("compression format %q must be one of %v", name, formats)
	}
	return format, nil
}

// Suffix is the file suffix a file in the format ends with; None has none.
func (f Format) Suffix() string { return suffixes[f] }

// FromName is the format a file name's suffix says it is in: None when it
// ends in no compressed format's suffix.
func FromName(name string) Format {
	for _, format := range formats[1:] {
		if strings.HasSuffix(name, format.Suffix()) {
			return format
		}
	}
	return None
}

// NewWriter compresses what is written to it into w. Close flushes it, and
// must be called for the output to be complete; it does not close w.
func (f Format) NewWriter(w io.Writer) (io.WriteCloser, error) {
	switch f {
	case None:
		return nopWriteCloser{w}, nil
	case Gzip:
		return gzip.NewWriter(w), nil
	case Zstd:
		return zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderCRC(true))
	case Zip:
		archive := zip.NewWriter(w)
		entry, err := archive.CreateHeader(&zip.FileHeader{Name: zipEntry, Method: zip.Deflate, Modified: time.Unix(0, 0).UTC()})
		if err != nil {
			return nil, errors.Join(fmt.Errorf("zip: create entry: %w", err), archive.Close())
		}
		return zipWriter{Writer: entry, archive: archive}, nil
	default:
		return nil, fmt.Errorf("compression format %q must be one of %v", f, formats)
	}
}

// NewReader decompresses r. A zip is read from its central directory at the
// end, so r must then also be an io.ReaderAt whose size it reports: an
// *os.File or a *bytes.Reader. Close releases the decompressor, not r.
func (f Format) NewReader(r io.Reader) (io.ReadCloser, error) {
	switch f {
	case None:
		return io.NopCloser(r), nil
	case Gzip:
		return gzip.NewReader(r)
	case Zstd:
		decoder, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, fmt.Errorf("zstd: %w", err)
		}
		return decoder.IOReadCloser(), nil
	case Zip:
		return openZip(r)
	default:
		return nil, fmt.Errorf("compression format %q must be one of %v", f, formats)
	}
}

func openZip(r io.Reader) (io.ReadCloser, error) {
	at, ok := r.(io.ReaderAt)
	if !ok {
		return nil, fmt.Errorf("zip: a %T cannot be read at an offset", r)
	}
	size, err := sizeOf(r)
	if err != nil {
		return nil, err
	}
	archive, err := zip.NewReader(at, size)
	if err != nil {
		return nil, fmt.Errorf("zip: %w", err)
	}
	if len(archive.File) != 1 || archive.File[0].Name != zipEntry {
		names := make([]string, len(archive.File))
		for index, file := range archive.File {
			names[index] = file.Name
		}
		return nil, fmt.Errorf("zip: holds entries %q, where exactly one named %q was expected", names, zipEntry)
	}
	return archive.File[0].Open()
}

func sizeOf(r io.Reader) (int64, error) {
	switch typed := r.(type) {
	case interface{ Size() int64 }:
		return typed.Size(), nil
	case *os.File:
		info, err := typed.Stat()
		if err != nil {
			return 0, fmt.Errorf("zip: %w", err)
		}
		return info.Size(), nil
	default:
		return 0, fmt.Errorf("zip: a %T does not report its size", r)
	}
}

type zipWriter struct {
	io.Writer
	archive *zip.Writer
}

func (w zipWriter) Close() error { return w.archive.Close() }

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
