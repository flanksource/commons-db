package git

import (
	"cmp"
	"context"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

// visibleSubscription delivers one view's events; checkout.mu guards it.
type visibleSubscription struct {
	view   *VisibleFilesystem
	events chan []VisibleEvent
	// revealed are the ignored files the view showed at the last batch.
	revealed map[string]fs.FileInfo
	release  func() bool
}

func sortedKeys[V any](values map[string]V) []string {
	return slices.Sorted(maps.Keys(values))
}

// Subscribe delivers batches of changes to the files the view shows until ctx
// ends or watching stops, then closes the channel. A subscriber that falls
// VisibleEventBuffer batches behind loses them for one rescan.
func (v *VisibleFilesystem) Subscribe(ctx context.Context) (<-chan []VisibleEvent, error) {
	if err := v.Err(); err != nil {
		return nil, err
	}
	follower := v.checkout.follower
	if follower == nil {
		return nil, ErrNotWatched
	}
	if err := v.lockRevealed(ctx); err != nil {
		return nil, err
	}
	defer v.checkout.mu.Unlock()
	subscription := &visibleSubscription{view: v, events: make(chan []VisibleEvent, VisibleEventBuffer), revealed: v.revealedFiles()}
	follower.subscriptions[subscription] = struct{}{}
	subscription.release = context.AfterFunc(ctx, func() {
		v.checkout.mu.Lock()
		defer v.checkout.mu.Unlock()
		follower.unsubscribe(subscription)
	})
	if v.rules.reveals {
		// Reveal once more now that the view is followed: a change made while
		// the ignored files were being read was reported to nobody, and the
		// folders they are in may not be watched yet.
		follower.report(nil)
	}
	return subscription.events, nil
}

// lockRevealed rereads the ignored files the view shows against the listing
// being served, and leaves checkout.mu locked unless it fails.
func (v *VisibleFilesystem) lockRevealed(ctx context.Context) error {
	for {
		listing, err := v.checkout.current()
		if err != nil {
			return err
		}
		revealed, err := v.reveal(ctx, listing)
		if err != nil {
			return err
		}
		v.checkout.mu.Lock()
		if v.checkout.err == nil && v.checkout.listing == listing {
			v.revealed = revealed
			return nil
		}
		v.checkout.mu.Unlock()
	}
}

// unsubscribe closes a subscription once. checkout.mu must be held.
func (f *visibleFollower) unsubscribe(subscription *visibleSubscription) {
	if _, open := f.subscriptions[subscription]; !open {
		return
	}
	delete(f.subscriptions, subscription)
	subscription.release()
	close(subscription.events)
}

// send never blocks. checkout.mu must be held: with a single sender, the
// emptied channel has room for the rescan.
func (s *visibleSubscription) send(batch []VisibleEvent) {
	select {
	case s.events <- batch:
		return
	default:
	}
	for {
		select {
		case <-s.events:
			continue
		default:
		}
		break
	}
	s.events <- []VisibleEvent{{Path: ".", Op: VisibleRescan}}
	if last := batch[len(batch)-1]; last.Op == VisibleError {
		s.events <- batch
	}
}

// revealed rereads the ignored files each subscribed view shows.
func (f *visibleFollower) revealed(listing *visibleTree) (map[*VisibleFilesystem]*visibleTree, error) {
	f.checkout.mu.RLock()
	var views []*VisibleFilesystem
	for subscription := range f.subscriptions {
		if subscription.view.rules.reveals {
			views = append(views, subscription.view)
		}
	}
	f.checkout.mu.RUnlock()
	revealed := make(map[*VisibleFilesystem]*visibleTree, len(views))
	for _, view := range views {
		if revealed[view] != nil {
			continue
		}
		var err error
		if revealed[view], err = view.reveal(f.ctx, listing); err != nil {
			return nil, err
		}
	}
	return revealed, nil
}

// publish serves the new listing and tells each subscriber what changed in its
// view.
func (f *visibleFollower) publish(before, after *visibleTree, revealed map[*VisibleFilesystem]*visibleTree, lost bool) {
	changed := map[string]VisibleOp{}
	if before != after {
		diffVisible(changed, listedFiles(before), listedFiles(after))
	}
	f.checkout.mu.Lock()
	defer f.checkout.mu.Unlock()
	f.checkout.listing = after
	for view, tree := range revealed {
		view.revealed = tree
	}
	for subscription := range f.subscriptions {
		batch := subscription.batch(changed)
		if lost {
			batch = []VisibleEvent{{Path: ".", Op: VisibleRescan}}
		}
		if len(batch) > 0 {
			subscription.send(batch)
		}
	}
}

// batch selects the changes the subscription's view shows, by their path in it,
// and adds those to the ignored files it reveals.
func (s *visibleSubscription) batch(changed map[string]VisibleOp) []VisibleEvent {
	ops := map[string]VisibleOp{}
	for name, op := range changed {
		if s.view.showsListed(name) {
			ops[name] = op
		}
	}
	if s.view.rules.reveals {
		revealed := s.view.revealedFiles()
		diffVisible(ops, s.revealed, revealed)
		s.revealed = revealed
	}
	batch := make([]VisibleEvent, 0, len(ops))
	for name, op := range ops {
		batch = append(batch, VisibleEvent{Path: relativeTo(s.view.base, name), Op: op})
	}
	slices.SortFunc(batch, func(a, b VisibleEvent) int { return cmp.Compare(a.Path, b.Path) })
	return batch
}

func relativeTo(base, name string) string {
	if base == "." {
		return name
	}
	return strings.TrimPrefix(name, base+"/")
}

// showsListed reports whether the view shows a file Git lists, or listed
// before the change being reported.
func (v *VisibleFilesystem) showsListed(full string) bool {
	if v.base != "." && !strings.HasPrefix(full, v.base+"/") {
		return false
	}
	for name := full; name != v.base; name = path.Dir(name) {
		if visible, _, matched := v.rules.match(name, name != full); matched && !visible {
			return false
		}
	}
	return true
}

// revealedFiles are the ignored files the view shows. checkout.mu must be held.
func (v *VisibleFilesystem) revealedFiles() map[string]fs.FileInfo {
	files := map[string]fs.FileInfo{}
	if v.revealed == nil {
		return files
	}
	for name, node := range v.revealed.nodes {
		if _, listed := v.checkout.listing.nodes[name]; !listed && !node.info.IsDir() && v.visibleLocked(name) {
			files[name] = node.info
		}
	}
	return files
}

func listedFiles(tree *visibleTree) map[string]fs.FileInfo {
	files := make(map[string]fs.FileInfo, len(tree.nodes))
	for name, node := range tree.nodes {
		if !node.info.IsDir() {
			files[name] = node.info
		}
	}
	return files
}

// diffVisible adds to ops what became of each file. One that left one set and
// joined the other, as when it stops being ignored, has changed.
func diffVisible(ops map[string]VisibleOp, before, after map[string]fs.FileInfo) {
	record := func(name string, op, opposite VisibleOp) {
		if ops[name] == opposite {
			op = VisibleChanged
		}
		ops[name] = op
	}
	for name, now := range after {
		was, existed := before[name]
		switch {
		case !existed:
			record(name, VisibleCreated, VisibleRemoved)
		case was.Size() != now.Size() || !was.ModTime().Equal(now.ModTime()):
			ops[name] = VisibleChanged
		}
	}
	for name := range before {
		if _, exists := after[name]; !exists {
			record(name, VisibleRemoved, VisibleCreated)
		}
	}
}
