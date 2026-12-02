package emulator

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

var observerSeq atomic.Int64

type observed struct {
	topic   string
	payload []byte
	retain  bool
}

// startMosquitto launches a disposable broker and returns its mqtt:// URL;
// the test is skipped when Docker is unavailable.
func startMosquitto(t *testing.T) string {
	t.Helper()
	testcontainers.SkipIfProviderIsNotHealthy(t)
	conf, err := filepath.Abs("../../../deploy/mosquitto/mosquitto.conf")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "eclipse-mosquitto:2",
			ExposedPorts: []string{"1883/tcp"},
			Files: []testcontainers.ContainerFile{{
				HostFilePath:      conf,
				ContainerFilePath: "/mosquitto/config/mosquitto.conf",
				FileMode:          0o644,
			}},
			WaitingFor: wait.ForListeningPort("1883/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start mosquitto: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(c) })
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := c.MappedPort(ctx, "1883/tcp")
	if err != nil {
		t.Fatal(err)
	}
	return "mqtt://" + net.JoinHostPort(host, port.Port())
}

// observe connects a raw client subscribed to every device topic.
func observe(t *testing.T, brokerURL string) <-chan observed {
	t.Helper()
	addr, err := brokerAddress(brokerURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan observed, 256)
	var once sync.Once
	cli := paho.NewClient(paho.ClientConfig{
		Conn: conn,
		OnPublishReceived: []func(paho.PublishReceived) (bool, error){
			func(p paho.PublishReceived) (bool, error) {
				select {
				case out <- observed{p.Packet.Topic, p.Packet.Payload, p.Packet.Retain}:
				default:
				}
				return true, nil
			},
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := cli.Connect(ctx, &paho.Connect{ClientID: fmt.Sprintf("observer-%d", observerSeq.Add(1)), CleanStart: true, KeepAlive: 30}); err != nil {
		t.Fatalf("observer connect: %v", err)
	}
	t.Cleanup(func() { once.Do(func() { _ = cli.Disconnect(&paho.Disconnect{}) }) })
	if _, err := cli.Subscribe(ctx, &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: "nexora/v1/devices/+/#", QoS: 1}}}); err != nil {
		t.Fatalf("observer subscribe: %v", err)
	}
	return out
}

// expect reads from msgs until match returns true or the timeout elapses.
func expect(t *testing.T, msgs <-chan observed, timeout time.Duration, what string, match func(observed) bool) observed {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case m := <-msgs:
			if match(m) {
				return m
			}
		case <-deadline:
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
	}
}

func isKind(id string, k protocol.Kind) func(observed) bool {
	return func(m observed) bool { return m.topic == protocol.Topic(id, k) }
}

func isStatus(id, state, reason string) func(observed) bool {
	return func(m observed) bool {
		if m.topic != protocol.Topic(id, protocol.KindStatus) {
			return false
		}
		var s protocol.Status
		return json.Unmarshal(m.payload, &s) == nil && s.State == state && s.Reason == reason
	}
}

func TestRunDeviceAgainstBroker(t *testing.T) {
	broker := startMosquitto(t)
	msgs := observe(t, broker)

	dev := NewFleet(1, 1)[0]
	faults := NewFaults()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = RunDevice(ctx, dev, ClientConfig{BrokerURL: broker, Interval: 3 * time.Second}, faults)
	}()
	t.Cleanup(func() { cancel(); <-done })

	hello := expect(t, msgs, 10*time.Second, "hello", isKind(dev.ID, protocol.KindHello))
	var h protocol.Hello
	if err := json.Unmarshal(hello.payload, &h); err != nil || protocol.ValidateHello(h) != nil {
		t.Fatalf("hello %s: %v", hello.payload, err)
	}
	if h.Type != dev.Type || h.Model != dev.Model {
		t.Fatalf("hello mismatch: %+v", h)
	}
	expect(t, msgs, 5*time.Second, "online status", isStatus(dev.ID, "online", ""))

	// A subscriber arriving late must see the retained online status.
	late := observe(t, broker)
	if m := expect(t, late, 5*time.Second, "retained online", isStatus(dev.ID, "online", "")); !m.retain {
		t.Fatal("online status was not retained")
	}

	var seqs []uint64
	for len(seqs) < 3 {
		m := expect(t, msgs, 8*time.Second, "telemetry", isKind(dev.ID, protocol.KindTelemetry))
		var tel protocol.Telemetry
		if err := json.Unmarshal(m.payload, &tel); err != nil {
			t.Fatal(err)
		}
		if _, err := protocol.ValidateTelemetry(tel, time.Now()); err != nil {
			t.Fatalf("telemetry invalid: %v", err)
		}
		seqs = append(seqs, tel.Seq)
	}
	if seqs[0] != 1 {
		t.Fatalf("first seq = %d, want 1", seqs[0])
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] <= seqs[i-1] {
			t.Fatalf("seq not increasing: %v", seqs)
		}
	}

	// An outage drops the TCP connection without DISCONNECT: the broker must
	// publish the Will, and the device must come back afterwards.
	faults.Outage(2 * time.Second)
	started := time.Now()
	expect(t, msgs, 5*time.Second, "will (offline/signal-loss)", isStatus(dev.ID, "offline", "signal-loss"))
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("will took %s; expected an immediate publish after an abrupt close", elapsed)
	}
	expect(t, msgs, 10*time.Second, "online after outage", isStatus(dev.ID, "online", ""))
	expect(t, msgs, 8*time.Second, "telemetry after outage", isKind(dev.ID, protocol.KindTelemetry))

	cancel()
	expect(t, msgs, 5*time.Second, "offline/power on shutdown", isStatus(dev.ID, "offline", "power"))
	<-done
	if runErr != nil {
		t.Fatalf("RunDevice returned %v", runErr)
	}

	// The clean shutdown status is retained for later subscribers.
	final := observe(t, broker)
	if m := expect(t, final, 5*time.Second, "retained offline", isStatus(dev.ID, "offline", "power")); !m.retain {
		t.Fatal("shutdown status was not retained")
	}
}

func TestRunDeviceRejectsBadConfig(t *testing.T) {
	dev := NewFleet(1, 1)[0]
	for name, cfg := range map[string]ClientConfig{
		"no interval": {BrokerURL: "mqtt://127.0.0.1:1883"},
		"bad scheme":  {BrokerURL: "http://127.0.0.1:1883", Interval: time.Second},
		"empty url":   {Interval: time.Second},
	} {
		if err := RunDevice(context.Background(), dev, cfg, NewFaults()); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestLossDelayGrowsAndIsCapped(t *testing.T) {
	r := &runner{backoff: backoffInitial}
	var prevNominal time.Duration
	for i := 0; i < 12; i++ {
		nominal := r.backoff
		delay := r.lossDelay()
		if delay < time.Duration(float64(nominal)*0.8) || delay > backoffMax {
			t.Fatalf("loss %d: delay %s outside [0.8*%s, %s]", i, delay, nominal, backoffMax)
		}
		if nominal < prevNominal {
			t.Fatalf("loss %d: backoff shrank from %s to %s", i, prevNominal, nominal)
		}
		prevNominal = nominal
	}
	if r.backoff != backoffMax {
		t.Fatalf("backoff = %s, want cap %s", r.backoff, backoffMax)
	}
	if first, second := (&runner{backoff: backoffInitial}), (&runner{backoff: 2 * backoffInitial}); first.lossDelay() >= second.lossDelay() {
		t.Fatal("a later loss must wait longer than an earlier one")
	}
}

// TestRunDeviceBacksOffAfterLoss runs two devices with the same id: each
// connect takes over the other's session, so both are repeatedly kicked off.
// Without backoff that is a tight redial loop.
func TestRunDeviceBacksOffAfterLoss(t *testing.T) {
	broker := startMosquitto(t)
	msgs := observe(t, broker)
	dev1, dev2 := NewFleet(1, 1)[0], NewFleet(1, 1)[0]
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, d := range []*Device{dev1, dev2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = RunDevice(ctx, d, ClientConfig{BrokerURL: broker, Interval: time.Hour}, NewFaults())
		}()
	}
	time.Sleep(4 * time.Second)
	cancel()
	wg.Wait()
	hellos := 0
	for {
		select {
		case m := <-msgs:
			if m.topic == protocol.Topic(dev1.ID, protocol.KindHello) {
				hellos++
			}
			continue
		default:
		}
		break
	}
	// Doubling backoff from 250 ms allows well under 12 connects in 4 s per
	// device; a hot loop would produce hundreds.
	if hellos > 24 {
		t.Fatalf("%d hellos in 4s: redial loop is not backing off", hellos)
	}
}
