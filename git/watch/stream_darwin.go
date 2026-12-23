//go:build darwin && cgo

package watch

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/flanksource/commons/logger"
	"github.com/fsnotify/fsevents"
)

const (
	// Available is whether this build can watch folders recursively.
	Available = true
	// streamLatency is how long FSEvents gathers the changes after the
	// first of a burst. The first change after a quiet period is delivered at
	// once.
	streamLatency = 500 * time.Millisecond
	// maxStreamPaths is the most paths one stream is given: the fsevents
	// binding's README reports "an internal macOS limitation of 4096 watched
	// paths".
	maxStreamPaths = 4096
	// streamBuffer keeps the FSEvents callback from waiting on the
	// receiver: a callback that blocks makes the service drop events.
	streamBuffer = 64
)

// StartStream watches roots recursively, delivering each batch of
// changes until the returned func is called; that func first has the service
// hand over the changes it is still gathering, and returns once every batch
// has been delivered. Events are per directory: they do not say which file
// changed in it.
func StartStream(roots []string, deliver func([]Event)) (func(), error) {
	if len(roots) > maxStreamPaths {
		return nil, fmt.Errorf("%d folders exceed the %d paths one file-event stream watches", len(roots), maxStreamPaths)
	}
	stream := &fsevents.EventStream{
		Paths:   roots,
		Latency: streamLatency,
		// No WatchRoot: it holds a descriptor on every ancestor of every path.
		// A moved folder is found by Folders.Moved instead.
		Flags:  fsevents.NoDefer,
		Events: make(chan []fsevents.Event, streamBuffer),
	}
	if err := stream.Start(); err != nil {
		return nil, fmt.Errorf("start the file-event stream: %w", err)
	}
	stopping, delivered := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(delivered)
		for {
			select {
			case batch := <-stream.Events:
				deliver(eventsOf(batch))
			case <-stopping:
				// Whatever the stream sent before it stopped is still owed.
				for {
					select {
					case batch := <-stream.Events:
						deliver(eventsOf(batch))
					default:
						return
					}
				}
			}
		}
	}()
	return func() {
		// The callback sends on stream.Events, so the goroutine above must keep
		// receiving while the stream flushes and stops.
		stream.Flush(true)
		stream.Stop()
		close(stopping)
		<-delivered
	}, nil
}

func eventsOf(batch []fsevents.Event) []Event {
	const lost = fsevents.MustScanSubDirs | fsevents.KernelDropped | fsevents.UserDropped | fsevents.Mount | fsevents.Unmount
	events := make([]Event, 0, len(batch))
	for _, event := range batch {
		if event.Flags&fsevents.HistoryDone != 0 {
			continue
		}
		if event.Flags&lost != 0 {
			// The service reports a loss once for every watched path.
			logger.Debugf("file events lost under %s (flags %#x)", event.Path, uint32(event.Flags))
		}
		events = append(events, Event{
			Path:   filepath.Join(string(filepath.Separator), event.Path),
			Rescan: event.Flags&lost != 0,
		})
	}
	return events
}
