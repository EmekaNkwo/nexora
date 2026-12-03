package ingest

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
)

func TestSubscribeAll(t *testing.T) {
	filters := []paho.SubscribeOptions{{Topic: "a"}, {Topic: "b"}}
	tests := []struct {
		name    string
		ack     *paho.Suback
		err     error
		wantErr string
	}{
		{name: "all granted", ack: &paho.Suback{Reasons: []byte{1, 0}}},
		{name: "send error", err: errors.New("boom"), wantErr: "boom"},
		{name: "filter refused", ack: &paho.Suback{Reasons: []byte{1, 0x87}}, wantErr: "0x87"},
		{name: "short suback", ack: &paho.Suback{Reasons: []byte{1}}, wantErr: "unexpected suback"},
		{name: "nil suback", wantErr: "unexpected suback"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			send := func(context.Context, *paho.Subscribe) (*paho.Suback, error) { return tt.ack, tt.err }
			err := subscribeAll(context.Background(), send, filters)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestSubscriptionSubscribedDefaultsFalse(t *testing.T) {
	var s Subscription
	if s.Subscribed() {
		t.Fatal("new subscription must not report subscribed")
	}
	s.markSubscribed(s.connectionUp())
	if !s.Subscribed() {
		t.Fatal("want subscribed after store")
	}
}

func TestSubscribeLoopRetriesUntilSuccess(t *testing.T) {
	var s Subscription
	gen := s.connectionUp()
	calls := 0
	s.subscribeLoop(context.Background(), gen, time.Millisecond, 4*time.Millisecond, func(context.Context) error {
		calls++
		if calls < 3 {
			return errors.New("refused")
		}
		return nil
	})
	if calls != 3 || !s.Subscribed() {
		t.Fatalf("calls = %d, subscribed = %v; want 3, true", calls, s.Subscribed())
	}
}

func TestSubscribeLoopDropDuringInFlightSubscribeStaysUnsubscribed(t *testing.T) {
	var s Subscription
	gen := s.connectionUp()
	s.subscribeLoop(context.Background(), gen, time.Millisecond, time.Millisecond, func(context.Context) error {
		s.connectionDown() // connection drops while the SUBACK is in flight
		return nil
	})
	if s.Subscribed() {
		t.Fatal("stale subscribe marked a dropped connection as subscribed")
	}
}

func TestSubscribeLoopStopsWhenGenerationChanges(t *testing.T) {
	var s Subscription
	gen := s.connectionUp()
	calls := 0
	s.subscribeLoop(context.Background(), gen, time.Millisecond, time.Millisecond, func(context.Context) error {
		calls++
		s.connectionDown()
		return errors.New("refused")
	})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (loop must stop after the connection generation changed)", calls)
	}
}

func TestSubscribeLoopStopsOnContextCancel(t *testing.T) {
	var s Subscription
	gen := s.connectionUp()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.subscribeLoop(ctx, gen, time.Hour, time.Hour, func(context.Context) error { return errors.New("refused") })
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("subscribeLoop did not stop on context cancel")
	}
	if s.Subscribed() {
		t.Fatal("must not be subscribed")
	}
}

func TestSubscribeLoopSupersededDuringBackoffReturnsPromptly(t *testing.T) {
	var s Subscription
	gen := s.connectionUp()
	failed := make(chan struct{})
	done := make(chan struct{})
	go func() {
		s.subscribeLoop(context.Background(), gen, time.Hour, time.Hour, func(context.Context) error {
			close(failed)
			return errors.New("refused")
		})
		close(done)
	}()
	<-failed
	time.Sleep(50 * time.Millisecond) // let the loop enter its backoff sleep
	s.connectionDown()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("superseded loop lingered through its backoff sleep")
	}
}

func TestSubscribeLoopDoesNotLogRetryDuringShutdown(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	var s Subscription
	gen := s.connectionUp()
	ctx, cancel := context.WithCancel(context.Background())
	s.subscribeLoop(ctx, gen, time.Hour, time.Hour, func(context.Context) error {
		cancel()
		return context.Canceled
	})
	if strings.Contains(buf.String(), "will retry") {
		t.Fatalf("logged a retry during shutdown: %s", buf.String())
	}
}
