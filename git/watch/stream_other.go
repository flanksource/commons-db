//go:build !darwin || !cgo

package watch

// Available is false where no recursive file-event source is compiled in.
const Available = false

// StartStream must not be called unless Available.
func StartStream(_ []string, _ func([]Event)) (func(), error) {
	panic("watch.StartStream called in a build without recursive file events")
}
