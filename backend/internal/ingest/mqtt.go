package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	keepAliveSeconds             = 30
	sessionExpirySeconds         = 60
	connectWait                  = 10 * time.Second
	subscribeTimeout             = 10 * time.Second
	clientIDPrefix               = "nexora-server-"
	fallbackHostname             = "unknown"
	qosAtMostOnce           byte = 0
	qosAtLeastOnce          byte = 1
	subscribeBackoffBase         = time.Second
	subscribeBackoffCeiling      = 30 * time.Second
	subackFailure           byte = 0x80 // SUBACK reason codes at or above this refuse the filter
)

// Subscription is a live broker connection plus whether its topic subscription is active.
type Subscription struct {
	*autopaho.ConnectionManager

	mu         sync.Mutex
	gen        uint64 // connection generation; bumped on every connect and drop
	subscribed bool
	genDone    chan struct{} // closed when the current generation ends
}

// Subscribed reports whether the broker connection is up and a SUBACK accepted every filter.
func (s *Subscription) Subscribed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.subscribed
}

// connectionUp starts a new connection generation and returns it.
func (s *Subscription) connectionUp() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endGenerationLocked()
	s.genDone = make(chan struct{})
	s.gen++
	return s.gen
}

// endGenerationLocked closes the live generation's done channel; the caller holds s.mu.
func (s *Subscription) endGenerationLocked() {
	if s.genDone != nil {
		close(s.genDone)
		s.genDone = nil
	}
	s.subscribed = false
}

// superseded returns a channel that is closed once gen is no longer the live generation.
func (s *Subscription) superseded(gen uint64) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen || s.genDone == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return s.genDone
}

// connectionDown ends the current generation, invalidating any in-flight subscribe.
func (s *Subscription) connectionDown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endGenerationLocked()
	s.gen++
}

// current reports whether gen is still the live connection generation.
func (s *Subscription) current(gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen == gen
}

// markSubscribed sets the flag only if gen is still live, and reports whether it did.
func (s *Subscription) markSubscribed(gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return false
	}
	s.subscribed = true
	return true
}

// subscribeLoop calls attempt until it succeeds, backing off from base up to ceiling between
// failures. It stops when ctx ends or the connection generation changes, and only marks the
// subscription active if gen is still live when attempt succeeds.
func (s *Subscription) subscribeLoop(ctx context.Context, gen uint64, base, ceiling time.Duration, attempt func(context.Context) error) {
	delay := base
	for s.current(gen) {
		err := attempt(ctx)
		if err == nil {
			s.markSubscribed(gen)
			return
		}
		if !s.current(gen) {
			return
		}
		if ctx.Err() != nil {
			return // shutting down: not worth a retry log
		}
		slog.Error("ingest subscribe failed, will retry", "err", err, "retry_in", delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.superseded(gen):
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(delay*2, ceiling)
	}
}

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
		return nil, fmt.Errorf("parse broker url: %w", redactURLError(err))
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
			gen := sub.connectionUp()
			go sub.subscribeLoop(ctx, gen, subscribeBackoffBase, subscribeBackoffCeiling, func(ctx context.Context) error {
				subCtx, cancel := context.WithTimeout(ctx, subscribeTimeout)
				defer cancel()
				return subscribeAll(subCtx, cm.Subscribe, filters)
			})
		},
		OnConnectionDown: func() bool {
			sub.connectionDown()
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
		return nil, fmt.Errorf("mqtt broker %s not reachable within %s: %w", u.Redacted(), connectWait, err)
	}
	return sub, nil
}

// redactURLError strips the offending URL (which may hold credentials) from a url.Parse error.
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
