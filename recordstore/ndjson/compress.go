// Sealed streams kept in a sealed format: a sealed stream's file is rewritten
// as <file><suffix> by the format's codec, read linearly, and written plain
// again when the stream reopens.
package ndjson

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/flanksource/commons-db/recordstore/compression"
)

// SealedCodec keeps a sealed stream's committed lines — {"seq":N,"row":{…}}
// per line, as the plain file holds them — in a file of its own format, and
// reads the same lines back from it.
type SealedCodec interface {
	// Suffix ends the name of a data file in the format, and is how a file
	// names its format: no two codecs share one.
	Suffix() string
	Encode(w io.Writer, lines io.Reader) error
	// Decode returns the file's lines; closing it does not close file.
	Decode(file *os.File) (io.ReadCloser, error)
}

var (
	sealedMu     sync.RWMutex
	sealedCodecs = map[string]SealedCodec{}
)

func init() {
	for _, format := range compression.Formats()[1:] {
		RegisterSealed(string(format), compressedLines{format})
	}
}

// RegisterSealed makes codec the sealed format name. Registering a name or a
// suffix twice panics, as a program wiring two codecs to one is broken.
func RegisterSealed(name string, codec SealedCodec) {
	sealedMu.Lock()
	defer sealedMu.Unlock()
	if _, taken := sealedCodecs[name]; taken {
		panic(fmt.Sprintf("ndjson: sealed format %q is already registered", name))
	}
	for other, registered := range sealedCodecs {
		if registered.Suffix() == codec.Suffix() {
			panic(fmt.Sprintf("ndjson: sealed format %q takes suffix %q, which %q already has", name, codec.Suffix(), other))
		}
	}
	sealedCodecs[name] = codec
}

// SealedFormats are the sealed formats this build writes and reads, sorted.
func SealedFormats() []string {
	sealedMu.RLock()
	defer sealedMu.RUnlock()
	return slices.Sorted(maps.Keys(sealedCodecs))
}

func sealedCodec(name string) (SealedCodec, error) {
	sealedMu.RLock()
	defer sealedMu.RUnlock()
	codec, ok := sealedCodecs[name]
	if !ok {
		return nil, fmt.Errorf("sealed format %q is not one this build has, %q",
			name, slices.Sorted(maps.Keys(sealedCodecs)))
	}
	return codec, nil
}

// codecOf is the codec a data file name's suffix names, or nil for a plain
// file.
func codecOf(file string) SealedCodec {
	sealedMu.RLock()
	defer sealedMu.RUnlock()
	for _, codec := range sealedCodecs {
		if strings.HasSuffix(file, codec.Suffix()) {
			return codec
		}
	}
	return nil
}

// plainName is a data file's name without its sealed format's suffix.
func plainName(file string) string {
	if codec := codecOf(file); codec != nil {
		return strings.TrimSuffix(file, codec.Suffix())
	}
	return file
}

// linesFrom opens state's data file positioned at the line of seq first, and
// returns a reader of its committed lines from there, and how many committed
// bytes of the plain lines come before it. A plain file is bisected to the
// line; a sealed one is read through the lines before it, which start at the
// stream's low seq, one line per seq.
func (b *Backend) linesFrom(state sidecar, first int64) (*bufio.Reader, int64, io.Closer, error) {
	path := b.dataPath(state)
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("stream %q: open %s: %w", state.Stream, path, err)
	}
	codec := codecOf(state.File)
	if codec == nil {
		offset, err := lineAfter(file, state.Bytes, first-1)
		if err != nil {
			return nil, 0, nil, errors.Join(fmt.Errorf("stream %q: find seq %d in %s: %w", state.Stream, first, path, err), file.Close())
		}
		return bufio.NewReader(io.NewSectionReader(file, offset, state.Bytes-offset)), offset, file, nil
	}
	decoded, err := codec.Decode(file)
	if err != nil {
		return nil, 0, nil, errors.Join(fmt.Errorf("stream %q: read %s: %w", state.Stream, path, err), file.Close())
	}
	closer := closers{decoded, file}
	reader := bufio.NewReader(decoded)
	var skipped int64
	for seq := state.LowSeq; seq < first; seq++ {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return nil, 0, nil, errors.Join(fmt.Errorf("stream %q: %s: seq %d: %w", state.Stream, path, seq, err), closer.Close())
		}
		skipped += int64(len(line))
	}
	return reader, skipped, closer, nil
}

// sealFile rewrites state's data file in the backend's sealed format, commits
// the sidecar naming it, and removes the plain file, returning the new
// sidecar. The sealed file is written under a temporary name and renamed into
// place, so a crash leaves the plain stream and at most an orphan file.
func (b *Backend) sealFile(state sidecar) (sidecar, error) {
	source := b.dataPath(state)
	packed := state
	packed.File = state.File + b.sealed.Suffix()
	packed, err := b.rewrite(state, packed, b.sealed)
	if err != nil {
		return sidecar{}, err
	}
	return packed, removeFile(source)
}

// unsealFile rewrites a sealed data file plain again, for a stream being
// appended to once more.
func (b *Backend) unsealFile(state sidecar) (sidecar, error) {
	source := b.dataPath(state)
	unpacked := state
	unpacked.File = plainName(state.File)
	unpacked, err := b.rewrite(state, unpacked, nil)
	if err != nil {
		return sidecar{}, err
	}
	return unpacked, removeFile(source)
}

// rewrite writes state's committed lines into target's data file, through
// codec or plain when it is nil, and commits target's sidecar, its Bytes the
// plain bytes written.
func (b *Backend) rewrite(state, target sidecar, codec SealedCodec) (sidecar, error) {
	lines, _, source, err := b.linesFrom(state, state.LowSeq)
	if err != nil {
		return sidecar{}, err
	}
	defer func() { _ = source.Close() }()
	path := b.dataPath(target)
	temporary, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return sidecar{}, fmt.Errorf("stream %q: create %s: %w", state.Stream, path, err)
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	written, copyErr := writeLines(temporary, lines, codec)
	if err := errors.Join(copyErr, temporary.Sync(), temporary.Close()); err != nil {
		return sidecar{}, fmt.Errorf("stream %q: write %s: %w", state.Stream, path, err)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return sidecar{}, fmt.Errorf("stream %q: place %s: %w", state.Stream, path, err)
	}
	target.Bytes = written
	return target, b.writeSidecar(target)
}

// writeLines writes lines to w through codec, or as they are when it is nil,
// and returns how many bytes of plain lines it wrote.
func writeLines(w io.Writer, lines io.Reader, codec SealedCodec) (int64, error) {
	counted := &countingReader{reader: lines}
	if codec == nil {
		_, err := io.Copy(w, counted)
		return counted.read, err
	}
	err := codec.Encode(w, counted)
	return counted.read, err
}

type countingReader struct {
	reader io.Reader
	read   int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	c.read += int64(n)
	return n, err
}

// compressedLines is a sealed format that compresses the plain lines.
type compressedLines struct{ format compression.Format }

func (c compressedLines) Suffix() string { return c.format.Suffix() }

func (c compressedLines) Encode(w io.Writer, lines io.Reader) error {
	writer, err := c.format.NewWriter(w)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(writer, lines)
	return errors.Join(copyErr, writer.Close())
}

func (c compressedLines) Decode(file *os.File) (io.ReadCloser, error) {
	return c.format.NewReader(file)
}

// closers closes each in order, joining their errors.
type closers []io.Closer

func (c closers) Close() error {
	var errs []error
	for _, closer := range c {
		errs = append(errs, closer.Close())
	}
	return errors.Join(errs...)
}
