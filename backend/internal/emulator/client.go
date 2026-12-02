package emulator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/url"
	"time"

	"github.com/eclipse/paho.golang/paho"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	keepAliveSeconds  = 10
	dialTimeout       = 5 * time.Second
	connectTimeout    = 10 * time.Second
	publishTimeout    = 5 * time.Second
	shutdownTimeout   = 3 * time.Second
	closeWaitTimeout  = 2 * time.Second
	backoffInitial    = 250 * time.Millisecond
	backoffMax        = 10 * time.Second
	reconnectSpread   = time.Second
	maxStepSeconds    = 30.0
	intervalJitter    = 0.1
	defaultBrokerPort = "1883"
	qosAtLeastOnce    = 1
	qosAtMostOnce     = 0
	reasonSignalLoss  = "signal-loss"
	reasonPower       = "power"
	stateOnline       = "online"
	stateOffline      = "offline"
)

// willPayload is what the broker publishes if the device vanishes without a
// DISCONNECT.
var willPayload = []byte(`{"state":"offline","reason":"` + reasonSignalLoss + `"}`)

// ClientConfig configures RunDevice.
type ClientConfig struct {
	// BrokerURL is the broker address, for example "mqtt://127.0.0.1:1883".
	// Only the mqtt:// and tcp:// schemes are supported.
	BrokerURL string
	// Interval is the nominal time between telemetry frames; each gap is
	// jittered by up to +/-10%.
	Interval time.Duration
}

// brokerAddress turns a broker URL into a host:port dial address.
func brokerAddress(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse broker url %q: %w", raw, err)
	}
	if u.Scheme != "mqtt" && u.Scheme != "tcp" {
		return "", fmt.Errorf("broker url %q: unsupported scheme %q (want mqtt or tcp)", raw, u.Scheme)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("broker url %q: missing host", raw)
	}
	port := u.Port()
	if port == "" {
		port = defaultBrokerPort
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

// RunDevice runs one emulated device as its own MQTT client until ctx is
// cancelled. It connects with a retained signal-loss Will, publishes hello and
// a retained online status, then telemetry every cfg.Interval.
//
// While faults reports an outage the connection is closed without a DISCONNECT
// so the broker fires the Will; the device redials once the outage ends. An
// unexpected connection loss is retried with exponential backoff. On
// cancellation the device publishes a retained offline status (reason
// "power") and disconnects cleanly. RunDevice returns an error only for an
// invalid configuration.
func RunDevice(ctx context.Context, d *Device, cfg ClientConfig, faults *Faults) error {
	addr, err := brokerAddress(cfg.BrokerURL)
	if err != nil {
		return err
	}
	if cfg.Interval <= 0 {
		return fmt.Errorf("telemetry interval must be positive, got %s", cfg.Interval)
	}
	hello := protocol.Hello{
		Type: d.Type, Model: d.Model, Firmware: d.Firmware,
		Location: protocol.Location{Lat: d.Lat, Lng: d.Lng, Site: d.Site.Name, City: d.Site.City, Region: d.Site.Region},
	}
	if err := protocol.ValidateHello(hello); err != nil {
		return fmt.Errorf("device %s: invalid hello: %w", d.ID, err)
	}
	if faults == nil {
		faults = NewFaults()
	}

	r := &runner{dev: d, addr: addr, interval: cfg.Interval, faults: faults, hello: hello}
	backoff := backoffInitial
	for ctx.Err() == nil {
		if wait := time.Until(faults.OutageUntil()); wait > 0 {
			sleep(ctx, wait+time.Duration(rand.Int64N(int64(reconnectSpread))))
			continue
		}
		conn, err := r.connect(ctx)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			slog.Warn("emulator device connect failed", "device", d.ID, "err", err, "retry_in", backoff)
			sleep(ctx, backoff)
			backoff = min(backoff*2, backoffMax)
			continue
		}
		backoff = backoffInitial
		r.serve(ctx, conn)
	}
	return nil
}

// runner holds the per-device state that survives reconnects.
type runner struct {
	dev      *Device
	addr     string
	interval time.Duration
	faults   *Faults
	hello    protocol.Hello
	seq      uint64
}

// link is one live broker connection.
type link struct {
	client *paho.Client
	conn   net.Conn
}

func (r *runner) connect(ctx context.Context) (*link, error) {
	dialCtx, cancelDial := context.WithTimeout(ctx, dialTimeout)
	defer cancelDial()
	var dialer net.Dialer
	conn, err := dialer.DialContext(dialCtx, "tcp", r.addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", r.addr, err)
	}
	client := paho.NewClient(paho.ClientConfig{ClientID: r.dev.ID, Conn: conn})

	connectCtx, cancelConnect := context.WithTimeout(ctx, connectTimeout)
	defer cancelConnect()
	_, err = client.Connect(connectCtx, &paho.Connect{
		ClientID:   r.dev.ID,
		CleanStart: true,
		KeepAlive:  keepAliveSeconds,
		WillMessage: &paho.WillMessage{
			Topic:   protocol.Topic(r.dev.ID, protocol.KindStatus),
			QoS:     qosAtLeastOnce,
			Retain:  true,
			Payload: willPayload,
		},
	})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("mqtt connect: %w", err)
	}
	return &link{client: client, conn: conn}, nil
}

// serve drives one connection until the context ends, an outage begins or the
// connection drops.
func (r *runner) serve(ctx context.Context, l *link) {
	if err := r.announce(ctx, l); err != nil {
		slog.Warn("emulator device announce failed", "device", r.dev.ID, "err", err)
		r.abort(l)
		return
	}

	timer := time.NewTimer(r.nextInterval())
	defer timer.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			r.shutdown(ctx, l)
			return
		case <-l.client.Done():
			return
		case <-timer.C:
		}

		now := time.Now()
		if r.faults.InOutage(now) {
			// Abrupt close, no DISCONNECT: the broker publishes the Will.
			r.abort(l)
			return
		}
		dt := min(now.Sub(last).Seconds(), maxStepSeconds)
		last = now
		if err := r.publishTelemetry(ctx, l, now, dt); err != nil {
			if ctx.Err() == nil {
				slog.Warn("emulator device publish failed", "device", r.dev.ID, "err", err)
			}
			r.abort(l)
			return
		}
		timer.Reset(r.nextInterval())
	}
}

func (r *runner) nextInterval() time.Duration {
	factor := 1 - intervalJitter + 2*intervalJitter*r.dev.Rng.Next()
	return time.Duration(float64(r.interval) * factor)
}

func (r *runner) announce(ctx context.Context, l *link) error {
	if err := publishJSON(ctx, l.client, protocol.Topic(r.dev.ID, protocol.KindHello), qosAtLeastOnce, false, r.hello); err != nil {
		return fmt.Errorf("publish hello: %w", err)
	}
	status := protocol.Status{State: stateOnline, Firmware: r.dev.Firmware, TS: time.Now().UnixMilli()}
	if err := publishJSON(ctx, l.client, protocol.Topic(r.dev.ID, protocol.KindStatus), qosAtLeastOnce, true, status); err != nil {
		return fmt.Errorf("publish online status: %w", err)
	}
	return nil
}

func (r *runner) publishTelemetry(ctx context.Context, l *link, now time.Time, dt float64) error {
	values := r.dev.Step(now, dt, r.faults)
	r.seq++
	frame := protocol.Telemetry{Seq: r.seq, TS: now.UnixMilli(), Values: values}
	if err := publishJSON(ctx, l.client, protocol.Topic(r.dev.ID, protocol.KindTelemetry), qosAtMostOnce, false, frame); err != nil {
		return fmt.Errorf("publish telemetry: %w", err)
	}
	return nil
}

// abort closes the TCP connection without sending DISCONNECT and waits for the
// client to wind down.
func (r *runner) abort(l *link) {
	_ = l.conn.Close()
	select {
	case <-l.client.Done():
	case <-time.After(closeWaitTimeout):
	}
}

// shutdown announces a power-off and disconnects cleanly.
func (r *runner) shutdown(ctx context.Context, l *link) {
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	status := protocol.Status{State: stateOffline, Reason: reasonPower, TS: time.Now().UnixMilli()}
	if err := publishJSON(bg, l.client, protocol.Topic(r.dev.ID, protocol.KindStatus), qosAtLeastOnce, true, status); err != nil {
		slog.Warn("emulator device shutdown status failed", "device", r.dev.ID, "err", err)
	}
	if err := l.client.Disconnect(&paho.Disconnect{}); err != nil {
		slog.Debug("emulator device disconnect", "device", r.dev.ID, "err", err)
	}
}

// publishJSON marshals v and publishes it, failing on a negative PUBACK.
func publishJSON(ctx context.Context, c *paho.Client, topic string, qos byte, retain bool, v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	pubCtx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	resp, err := c.Publish(pubCtx, &paho.Publish{Topic: topic, QoS: qos, Retain: retain, Payload: payload})
	if err != nil {
		return err
	}
	if resp != nil && resp.ReasonCode >= 0x80 {
		return fmt.Errorf("broker rejected publish: reason code 0x%02x", resp.ReasonCode)
	}
	return nil
}

// sleep waits for d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
