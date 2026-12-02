package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"sync/atomic"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	keepAliveSeconds          = 30
	sessionExpirySeconds      = 60
	connectWait               = 10 * time.Second
	subscribeTimeout          = 10 * time.Second
	clientIDPrefix            = "nexora-server-"
	fallbackHostname          = "unknown"
	qosAtMostOnce        byte = 0
	qosAtLeastOnce       byte = 1
	subackFailure        byte = 0x80 // SUBACK reason codes at or above this refuse the filter
)

// Subscription is a live broker connection plus whether its topic subscription is active.
type Subscription struct {
	*autopaho.ConnectionManager
	subscribed atomic.Bool
}

// Subscribed reports whether the broker connection is up and the last SUBACK accepted every filter.
func (s *Subscription) Subscribed() bool { return s.subscribed.Load() }

// subscribeAll sends the filters and reports whether the broker accepted all of them.
func subscribeAll(ctx context.Context, send func(context.Context, *paho.Subscribe) (*paho.Suback, error), filters []paho.SubscribeOptions) error {
	ack, err := send(ctx, &paho.Subscribe{Subscriptions: filters})
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	if ack == nil || len(ack.Reasons) != len(filters) {
		return fmt.Errorf("subscribe: unexpected suback")
	}
	for i, rc := range ack.Reasons {
		if rc >= subackFailure {
			return fmt.Errorf("subscribe %s refused with reason code 0x%02x", filters[i].Topic, rc)
		}
	}
	return nil
}

// Subscribe connects to the broker at brokerURL and routes device messages to h.
// It fails if the connection is not up within 10 seconds.
func Subscribe(ctx context.Context, brokerURL string, h *Handler) (*Subscription, error) {
	u, err := url.Parse(brokerURL)
	if err != nil {
		return nil, fmt.Errorf("parse broker url %q: %w", brokerURL, err)
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = fallbackHostname
	}
	filters := []paho.SubscribeOptions{
		{Topic: protocol.TopicPrefix + "+/" + string(protocol.KindHello), QoS: qosAtLeastOnce},
		{Topic: protocol.TopicPrefix + "+/" + string(protocol.KindStatus), QoS: qosAtLeastOnce},
		{Topic: protocol.TopicPrefix + "+/" + string(protocol.KindTelemetry), QoS: qosAtMostOnce},
	}
	sub := &Subscription{}
	cfg := autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{u},
		KeepAlive:                     keepAliveSeconds,
		CleanStartOnInitialConnection: false,
		SessionExpiryInterval:         sessionExpirySeconds,
		ConnectTimeout:                connectWait,
		OnConnectionUp: func(cm *autopaho.ConnectionManager, _ *paho.Connack) {
			// OnConnectionUp must not block, so subscribe from a goroutine.
			go func() {
				subCtx, cancel := context.WithTimeout(ctx, subscribeTimeout)
				defer cancel()
				if err := subscribeAll(subCtx, cm.Subscribe, filters); err != nil {
					sub.subscribed.Store(false)
					slog.Error("ingest subscribe failed", "err", err)
					return
				}
				sub.subscribed.Store(true)
			}()
		},
		OnConnectionDown: func() bool {
			sub.subscribed.Store(false)
			return true // keep reconnecting
		},
		OnConnectError: func(err error) { slog.Warn("ingest mqtt connect failed", "err", err) },
		ClientConfig: paho.ClientConfig{
			ClientID: clientIDPrefix + host,
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){
				func(pr paho.PublishReceived) (bool, error) {
					h.Handle(ctx, pr.Packet.Topic, pr.Packet.Payload)
					return true, nil
				},
			},
		},
	}
	cm, err := autopaho.NewConnection(ctx, cfg)
	sub.ConnectionManager = cm
	if err != nil {
		return nil, fmt.Errorf("create mqtt connection: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, connectWait)
	defer cancel()
	if err := cm.AwaitConnection(waitCtx); err != nil {
		stopCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		_ = cm.Disconnect(stopCtx) // best effort: stop background reconnect attempts
		return nil, fmt.Errorf("mqtt broker %s not reachable within %s: %w", brokerURL, connectWait, err)
	}
	return sub, nil
}
