package registry

import (
	"context"
	"errors"
	"github.com/tucnak/telebot"
	"testing"
	"time"
)

func TestReentrantDispatchCapacityWaitIsCancellable(t *testing.T) {
	done := make(chan error, 1)
	var d *Dispatcher
	d = NewDispatcher(func() map[string]MuxPlugin {
		return map[string]MuxPlugin{"test": &testPlugin{process: func(m *telebot.Message) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			done <- d.DispatchContext(ctx, &telebot.Message{Chat: m.Chat})
		}}}
	}, 1, 1)
	if e := d.Dispatch(&telebot.Message{ID: 1, Chat: &telebot.Chat{ID: 1}}); e != nil {
		t.Fatal(e)
	}
	select {
	case e := <-done:
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("expected capacity timeout, got %v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("reentrant enqueue deadlocked worker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if e := d.Shutdown(ctx); e != nil {
		t.Fatal(e)
	}
}
