package curl

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

type Statistics struct {
	EffectiveURL     string  `json:"url_effective"`
	StatusCode       int     `json:"http_code"`
	Downloaded       float64 `json:"size_download"`
	Uploaded         float64 `json:"size_upload"`
	Redirects        int     `json:"num_redirects"`
	DNSSeconds       float64 `json:"time_namelookup"`
	ConnectSeconds   float64 `json:"time_connect"`
	TLSSeconds       float64 `json:"time_appconnect"`
	FirstByteSeconds float64 `json:"time_starttransfer"`
	TotalSeconds     float64 `json:"time_total"`
}

type Response struct {
	Statistics
	Diagnostics string
	Headers     http.Header
	Body        io.ReadCloser
}

type ExitError struct {
	Code     int
	Protocol Protocol
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("curl %s transfer failed (exit %d)", e.Protocol, e.Code)
}

func (r *Response) IsOK(codes ...int) bool {
	if len(codes) == 0 {
		return r.StatusCode == 0 || r.StatusCode >= 200 && r.StatusCode < 300
	}
	for _, code := range codes {
		if r.StatusCode == code {
			return true
		}
	}
	return false
}
func (r *Response) AsString() (string, error) {
	b, err := io.ReadAll(r.Body)
	return string(b), err
}
func (r *Response) Into(dest any) error {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dest)
}
func (r *Response) AsJSON() (map[string]any, error) {
	var obj map[string]any
	err := r.Into(&obj)
	return obj, err
}
