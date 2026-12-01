package profiles

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/flanksource/commons/text"
	"github.com/samber/oops"
)

// sampleRequestLimit bounds the body of every profile sample request. With the
// mapping preview naming its rows by sample id, the bodies left are drafts and
// the rows an expression tester sends.
const sampleRequestLimit = 2 << 20

// Codes a sample endpoint's JSON error carries, so a client can tell what went
// wrong without matching message text.
const (
	sampleCodeInvalidRequest  = "invalid_request"
	sampleCodePayloadTooLarge = "payload_too_large"
	sampleCodeSampleExpired   = "sample_expired"
)

// decodeSampleRequest reads one JSON request body into request, refusing
// unknown fields. An oversized body is a 413 whose error names the limit, so
// the caller can say what to shrink instead of echoing "http: request body too
// large".
func decodeSampleRequest(w http.ResponseWriter, r *http.Request, request any, operation string) (int, error) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, sampleRequestLimit))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(request)
	if err == nil {
		return 0, nil
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, oops.Code(sampleCodePayloadTooLarge).
			With("limitBytes", tooLarge.Limit).
			Hint("Send fewer or smaller rows.").
			Errorf("the %s request is larger than the %s limit", operation, text.HumanizeBytes(tooLarge.Limit))
	}
	return http.StatusBadRequest, oops.Code(sampleCodeInvalidRequest).Wrapf(err, "invalid %s request", operation)
}
