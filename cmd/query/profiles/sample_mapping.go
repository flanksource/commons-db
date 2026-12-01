package profiles

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/flanksource/commons-db/query"
	"github.com/samber/oops"
)

// sampleMappingRequest maps either a retained sample, named by the id
// /profile/sample returned, or rows the caller made itself, such as one value
// previewed as each data type. A sample's rows stay on the server: they are its
// own output, and sending them back on every edit pushed the preview over its
// request limit.
type sampleMappingRequest struct {
	Profile  query.Profile `json:"profile"`
	SampleID string        `json:"sampleId,omitempty"`
	Rows     []query.Row   `json:"rows,omitempty"`
}

func (h *profileSampleHandler) mapping(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSampleError(w, http.StatusMethodNotAllowed, mappingError(h, errors.New("mapping preview requires POST")))
		return
	}
	defer func() { _ = r.Body.Close() }()
	var request sampleMappingRequest
	if status, err := decodeSampleRequest(w, r, &request, "mapping preview"); err != nil {
		writeSampleError(w, status, mappingError(h, err))
		return
	}
	rows, status, err := h.mappingRows(request)
	if err != nil {
		writeSampleError(w, status, mappingError(h, err))
		return
	}
	ctx, cancel := h.ctx.Wrap(r.Context()).WithTimeout(profileSampleTimeout)
	defer cancel()
	result, err := query.PreviewMapping(ctx, request.Profile, rows)
	if err != nil {
		writeSampleError(w, http.StatusUnprocessableEntity, mappingError(h, err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(result); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// mappingRows resolves the request's input: the retained sample it names, or
// the rows it carries, and exactly one of the two.
func (h *profileSampleHandler) mappingRows(request sampleMappingRequest) ([]query.Row, int, error) {
	id := strings.TrimSpace(request.SampleID)
	switch {
	case id != "" && request.Rows != nil:
		return nil, http.StatusBadRequest, oops.Code(sampleCodeInvalidRequest).Errorf("send either sampleId or rows, not both")
	case id == "" && request.Rows == nil:
		return nil, http.StatusBadRequest, oops.Code(sampleCodeInvalidRequest).
			Errorf("send the sampleId /profile/sample returned, or the rows to map")
	case id == "":
		return request.Rows, 0, nil
	}
	rows, err := h.samples.rows(id)
	if errors.Is(err, errSampleExpired) {
		return nil, http.StatusGone, oops.Code(sampleCodeSampleExpired).With("sampleId", id).Wrap(err)
	}
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	return rows, 0, nil
}

func mappingError(h *profileSampleHandler, err error) error {
	return h.ctx.Oops().With("operation", "profile.sample.mapping").Wrap(err)
}
