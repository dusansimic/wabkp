package wa

import (
	"context"
	"errors"
	"reflect"
	"sync"
)

// Router sends whatsmeow events of all accounts to subscribers. Later phases
// (ingest, media, history) subscribe to the event types they need. They do not
// need to know about whatsmeow clients or handlers.
//
// Subscribers run inside the whatsmeow event loop of the account. They must be
// fast: write to Postgres, never call S3 or the network. If a subscriber
// returns an error, WhatsApp is not told that the event was handled and it
// sends the event again (at-least-once delivery). So subscribers must be
// idempotent.
type Router struct {
	mu     sync.RWMutex
	nextID uint64
	subs   map[reflect.Type][]subscriber
}

type subscriber struct {
	id uint64
	fn func(ctx context.Context, accountID int64, evt any) error
}

// NewRouter returns an empty router.
func NewRouter() *Router {
	return &Router{subs: make(map[reflect.Type][]subscriber)}
}

// Subscribe calls fn for every event of exactly type E, for all accounts.
// E is the pointer type that whatsmeow emits, for example *events.Message.
// Interface types are not supported. The returned function removes the
// subscription.
//
//	wa.Subscribe(router, func(ctx context.Context, accountID int64, evt *events.Message) error { ... })
func Subscribe[E any](r *Router, fn func(ctx context.Context, accountID int64, evt E) error) (unsubscribe func()) {
	typ := reflect.TypeFor[E]()
	return r.add(typ, func(ctx context.Context, accountID int64, evt any) error {
		return fn(ctx, accountID, evt.(E))
	})
}

func (r *Router) add(typ reflect.Type, fn func(ctx context.Context, accountID int64, evt any) error) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	id := r.nextID
	r.subs[typ] = append(r.subs[typ], subscriber{id: id, fn: fn})
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		list := r.subs[typ]
		for i, s := range list {
			if s.id == id {
				r.subs[typ] = append(list[:i:i], list[i+1:]...)
				return
			}
		}
	}
}

// dispatch calls all subscribers of the event type. It calls all of them even
// if one fails, and returns the joined errors.
func (r *Router) dispatch(ctx context.Context, accountID int64, evt any) error {
	r.mu.RLock()
	list := r.subs[reflect.TypeOf(evt)]
	r.mu.RUnlock()
	var errs []error
	for _, s := range list {
		if err := s.fn(ctx, accountID, evt); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
