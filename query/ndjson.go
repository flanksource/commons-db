package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"time"
)

type ndjsonRow struct {
	row Row
	err error
}

// NDJSONPages reads JSON objects incrementally. The caller owns the reader and
// must unblock it when the consumer stops reading.
func NDJSONPages(ctx context.Context, reader io.Reader, limit int, decode func(json.RawMessage) ([]Row, error)) iter.Seq2[Page, error] {
	return func(yield func(Page, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		input := make(chan ndjsonRow)
		go readNDJSON(ctx, reader, decode, input)
		bufferNDJSON(ctx, min(limit, 50), input, yield)
	}
}

func readNDJSON(ctx context.Context, reader io.Reader, decode func(json.RawMessage) ([]Row, error), input chan<- ndjsonRow) {
	defer close(input)
	decoder := json.NewDecoder(reader)
	for line := 1; ; line++ {
		var raw json.RawMessage
		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			return
		}
		if err == nil && raw[0] != '{' {
			err = errors.New("expected a JSON object")
		}
		var rows []Row
		if err == nil {
			rows, err = decodeNDJSONObject(raw, decode)
		}
		if err != nil {
			sendNDJSON(ctx, input, ndjsonRow{err: fmt.Errorf("ndjson object %d: %w", line, err)})
			return
		}
		for _, row := range rows {
			if !sendNDJSON(ctx, input, ndjsonRow{row: row}) {
				return
			}
		}
	}
}

func decodeNDJSONObject(raw json.RawMessage, decode func(json.RawMessage) ([]Row, error)) ([]Row, error) {
	if decode != nil {
		return decode(raw)
	}
	var row Row
	if err := json.Unmarshal(raw, &row); err != nil {
		return nil, err
	}
	return []Row{row}, nil
}

func sendNDJSON(ctx context.Context, input chan<- ndjsonRow, row ndjsonRow) bool {
	select {
	case input <- row:
		return true
	case <-ctx.Done():
		return false
	}
}

func bufferNDJSON(ctx context.Context, limit int, input <-chan ndjsonRow, yield func(Page, error) bool) {
	var rows []Row
	var tick <-chan time.Time
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case item, ok := <-input:
			if !ok || item.err != nil {
				finishNDJSON(rows, item.err, yield)
				return
			}
			if len(rows) == 0 {
				timer.Reset(250 * time.Millisecond)
				tick = timer.C
			}
			rows = append(rows, item.row)
			if len(rows) >= limit {
				if !yield(Page{Rows: rows, HasMore: true}, nil) {
					return
				}
				rows, tick = nil, nil
				timer.Stop()
			}
		case <-tick:
			if !yield(Page{Rows: rows, HasMore: true}, nil) {
				return
			}
			rows, tick = nil, nil
		case <-ctx.Done():
			finishNDJSON(rows, ctx.Err(), yield)
			return
		}
	}
}

func finishNDJSON(rows []Row, err error, yield func(Page, error) bool) {
	if (len(rows) > 0 || err == nil) && !yield(Page{Rows: rows, Truncated: err != nil}, nil) {
		return
	}
	if err != nil {
		yield(Page{}, err)
	}
}
