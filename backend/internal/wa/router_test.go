package wa

import (
	"context"
	"errors"
	"testing"

	"go.mau.fi/whatsmeow/types/events"
)

func TestRouterDispatchByType(t *testing.T) {
	r := NewRouter()
	var connected, messages []int64
	Subscribe(r, func(_ context.Context, id int64, _ *events.Connected) error {
		connected = append(connected, id)
		return nil
	})
	unsub := Subscribe(r, func(_ context.Context, id int64, _ *events.Message) error {
		messages = append(messages, id)
		return nil
	})

	ctx := context.Background()
	_ = r.dispatch(ctx, 1, &events.Connected{})
	_ = r.dispatch(ctx, 2, &events.Message{})
	_ = r.dispatch(ctx, 3, &events.Disconnected{}) // no subscriber
	unsub()
	_ = r.dispatch(ctx, 4, &events.Message{})

	if len(connected) != 1 || connected[0] != 1 {
		t.Errorf("connected = %v", connected)
	}
	if len(messages) != 1 || messages[0] != 2 {
		t.Errorf("messages = %v", messages)
	}
}

func TestRouterErrorsAreJoinedAndAllSubscribersRun(t *testing.T) {
	r := NewRouter()
	boom := errors.New("boom")
	ran := 0
	Subscribe(r, func(context.Context, int64, *events.Message) error { ran++; return boom })
	Subscribe(r, func(context.Context, int64, *events.Message) error { ran++; return nil })

	err := r.dispatch(context.Background(), 1, &events.Message{})
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
	if ran != 2 {
		t.Errorf("ran = %d, want 2", ran)
	}
}
