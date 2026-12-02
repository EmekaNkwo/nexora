package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"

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
	s.subscribed.Store(true)
	if !s.Subscribed() {
		t.Fatal("want subscribed after store")
	}
}
