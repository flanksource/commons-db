// Package pubsubevents carries chunklog events as JSON over a pub/sub topic,
// so every node hears a commit as soon as it lands.
//
// It uses gocloud.dev/pubsub directly, opening topics and subscriptions by
// URL, because commons-db/pubsub only subscribes: it has no publishing side.
// The caller links the gocloud driver for its URL scheme, e.g. a blank import
// of gocloud.dev/pubsub/mempubsub for mem:// or gcppubsub for gcppubsub://.
package pubsubevents

import (
	"context"
	"encoding/json"
	"fmt"

	"gocloud.dev/pubsub"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Publisher sends events to a topic.
type Publisher struct{ topic *pubsub.Topic }

var _ chunklog.Publisher = (*Publisher)(nil)

// OpenPublisher opens the topic at url.
func OpenPublisher(ctx context.Context, url string) (*Publisher, error) {
	topic, err := pubsub.OpenTopic(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("pubsubevents: open topic: %w", err)
	}
	return &Publisher{topic: topic}, nil
}

func (p *Publisher) Publish(ctx context.Context, event chunklog.Event) error {
	body, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("pubsubevents: encode %s event: %w", event.Type, err)
	}
	if err := p.topic.Send(ctx, &pubsub.Message{Body: body}); err != nil {
		return fmt.Errorf("pubsubevents: publish %s event for %s: %w", event.Type, event.Stream, err)
	}
	return nil
}

// Close flushes pending sends and closes the topic.
func (p *Publisher) Close(ctx context.Context) error { return p.topic.Shutdown(ctx) }

// Subscriber receives events from a subscription.
type Subscriber struct {
	subscription *pubsub.Subscription
	onInvalid    func(error)
}

var _ chunklog.Subscriber = (*Subscriber)(nil)

// OpenSubscriber opens the subscription at url and reports malformed messages to onInvalid.
func OpenSubscriber(ctx context.Context, url string, onInvalid func(error)) (*Subscriber, error) {
	if onInvalid == nil {
		return nil, fmt.Errorf("pubsubevents: a decode error handler is required")
	}
	subscription, err := pubsub.OpenSubscription(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("pubsubevents: open subscription: %w", err)
	}
	return &Subscriber{subscription: subscription, onInvalid: onInvalid}, nil
}

// Subscribe delivers each event to fn, acking it after fn returns, until ctx
// ends, when it returns nil. A message that is not an event is acked, so it is
// not redelivered, and reported to onInvalid.
func (s *Subscriber) Subscribe(ctx context.Context, fn func(chunklog.Event), ready func()) error {
	ready()
	for {
		message, err := s.subscription.Receive(ctx)
		if err != nil && ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("pubsubevents: receive: %w", err)
		}
		var event chunklog.Event
		if err := json.Unmarshal(message.Body, &event); err != nil {
			message.Ack()
			s.onInvalid(fmt.Errorf("pubsubevents: decode message %s: %w", message.LoggableID, err))
			continue
		}
		fn(event)
		message.Ack()
	}
}

// Close closes the subscription.
func (s *Subscriber) Close(ctx context.Context) error { return s.subscription.Shutdown(ctx) }
