package context

import (
	"strconv"
	"sync/atomic"
)

// OnePasswordReader reads a 1Password secret reference for a host that has its
// own way to 1Password, such as a Worker that asks another one holding the
// service account.
//
// The reference it is given is op://<vault>/<item>/[<section>/]<field>, already
// checked. Values are never logged; an error is, so it must not hold the value or
// a token.
//
// An answer is cached, and given to every context derived from the one the reader
// was attached to, also to one that asks at the same time. So it must depend on
// the reference alone. ctx is for deadlines and tracing: a host whose callers may
// read different secrets attaches a reader for each identity.
type OnePasswordReader func(ctx Context, reference string) (string, error)

type onePasswordReaderKey struct{}

type attachedOnePasswordReader struct {
	reader OnePasswordReader
	// scope keeps what one reader answered from satisfying another's lookup.
	scope string
}

var onePasswordReaderScopes atomic.Uint64

// WithOnePasswordReader resolves every op:// reference through reader, and none
// through a service account token or `op`, even when reader fails. Each call
// makes a cache of its own, so attach a reader once and derive contexts from the
// result.
func (k Context) WithOnePasswordReader(reader OnePasswordReader) Context {
	if reader == nil {
		panic("1password reader is required")
	}
	return k.withOnePasswordReader(&attachedOnePasswordReader{
		reader: reader, scope: strconv.FormatUint(onePasswordReaderScopes.Add(1), 10),
	})
}

func (k Context) withOnePasswordReader(reader *attachedOnePasswordReader) Context {
	return k.WithValue(onePasswordReaderKey{}, reader).WithValue(readerScopeKey{}, reader.scope)
}

func (k Context) onePasswordReader() *attachedOnePasswordReader {
	reader, _ := k.Value(onePasswordReaderKey{}).(*attachedOnePasswordReader)
	return reader
}

func (r *attachedOnePasswordReader) read(ctx Context, reference string) (string, error) {
	checked, err := validateOnePasswordReference(reference)
	if err != nil {
		return "", err
	}
	return r.reader(ctx, checked)
}
