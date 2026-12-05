package nats

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

// TestSecuredSecuritySignalStreamOnTheChartsPermissions is ADR-0058 E1.2
// (#2343) on the gateway side, against a nats-server started from the NATS
// chart's own rendered config after the real bootstrap.sh ran:
//
//   - with the retention value at 3 days (the chart's clamp renders
//     NATS_SIGNALS_MAX_AGE=72h) the bootstrap gives the stream max_age 72h and
//     prints the window, and the gateway still starts;
//   - the gateway may publish on gateway.security.signal.v1.* and read the
//     stream's info, and may not create a consumer or pull Main's;
//   - a full stream refuses the publish (discard new): the first message is
//     still there, nothing old was evicted in silence.
func TestSecuredSecuritySignalStreamOnTheChartsPermissions(t *testing.T) {
	s := natstest.Start(t)
	// A small byte limit so the test can fill the stream; the chart's is 1 GiB.
	const maxBytes = 16 * 1024
	out := s.Bootstrap(t, map[string]string{
		"NATS_SIGNALS_MAX_AGE":   "72h",
		"NATS_SIGNALS_MAX_BYTES": fmt.Sprint(maxBytes),
	})
	if !strings.Contains(out, "effective max_age (the security-signal reconcile window) is 72h") {
		t.Fatalf("the bootstrap did not print the effective window:\n%s", out)
	}
	ctx := context.Background()

	// The gateway starts on the clamped stream: its real Connect binds and
	// verifies its own assets and is not refused by a short signal window.
	m := s.Material(natsconn.IdentityGateway)
	c, err := Connect(ctx, Config{URL: s.URL(), TLSCAFile: m.CAFile, TLSCertFile: m.CertFile, TLSKeyFile: m.KeyFile})
	if err != nil {
		t.Fatalf("Connect as the gateway with a 3-day signal window: %v\nserver log:\n%s", err, s.Log())
	}
	c.Close()

	nc := dialAs(t, s, natsconn.IdentityGateway)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	op := func() context.Context {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		t.Cleanup(cancel)
		return c
	}
	stream, err := js.Stream(op(), natsconn.SecuritySignalStream)
	if err != nil {
		t.Fatalf("stream info as the gateway: %v\nserver log:\n%s", err, s.Log())
	}
	cfg := stream.CachedInfo().Config
	if cfg.MaxAge != 72*time.Hour || cfg.Discard != jetstream.DiscardNew || cfg.Storage != jetstream.FileStorage ||
		cfg.MaxBytes != maxBytes || cfg.Duplicates != 12*time.Minute || cfg.MaxMsgsPerSubject != -1 ||
		len(cfg.Subjects) != 1 || cfg.Subjects[0] != natsconn.SecuritySignalSubjects {
		t.Fatalf("stream config = %+v; want file storage, discard new, max_age 72h, max_bytes %d, a 12m duplicate window on %s",
			cfg, maxBytes, natsconn.SecuritySignalSubjects)
	}

	// Publish until the byte limit refuses. Each message carries its event id
	// as Nats-Msg-Id, as the publisher of E1.4a will.
	body := []byte(strings.Repeat("x", 512))
	accepted := 0
	var refused error
	for i := range 4 * maxBytes / len(body) {
		_, err := js.Publish(op(), "gateway.security.signal.v1.content", body,
			jetstream.WithMsgID(fmt.Sprintf("00000000-0000-4000-8000-%012d", i)))
		if err != nil {
			refused = err
			break
		}
		accepted++
	}
	if refused == nil || accepted == 0 {
		t.Fatalf("accepted %d messages and no publish was refused; a full stream must refuse", accepted)
	}
	var apiErr *jetstream.APIError
	if !errors.As(refused, &apiErr) || !strings.Contains(strings.ToLower(refused.Error()), "maximum bytes") {
		t.Fatalf("the refusal was %v; want the stream's maximum-bytes refusal", refused)
	}
	info, err := stream.Info(op())
	if err != nil {
		t.Fatal(err)
	}
	if info.State.FirstSeq != 1 || info.State.Msgs != uint64(accepted) {
		t.Fatalf("after the refusal first_seq = %d, msgs = %d; want the first message kept and all %d accepted ones stored",
			info.State.FirstSeq, info.State.Msgs, accepted)
	}
	s.RequireNoViolations(t, natsconn.IdentityGateway)

	// What the gateway must NOT do: create a consumer (which could point a
	// push consumer's deliveries anywhere in GATEWAY), pull Main's consumer,
	// or publish outside the v1 signal subjects.
	filter := natsconn.SecuritySignalSubjects
	if _, err := js.CreateOrUpdateConsumer(op(), natsconn.SecuritySignalStream, jetstream.ConsumerConfig{Durable: "rogue", FilterSubject: filter}); err == nil {
		t.Error("the gateway created a consumer on the signal stream")
	}
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.CONSUMER.CREATE."+natsconn.SecuritySignalStream+".rogue."+filter)
	_ = nc.Publish("$JS.API.CONSUMER.MSG.NEXT."+natsconn.SecuritySignalStream+"."+natsconn.SecuritySignalConsumer, []byte(`{"batch":1}`))
	_ = nc.Publish("gateway.security.signal.v2.content", body)
	_ = nc.Flush()
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.CONSUMER.MSG.NEXT."+natsconn.SecuritySignalStream+"."+natsconn.SecuritySignalConsumer)
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "gateway.security.signal.v2.content")
}

// The bootstrap's consumer is the durable pull consumer the issue specifies.
func TestSecuredSecuritySignalConsumerShape(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	admin, err := jetstream.New(dialAs(t, s, natsconn.IdentityBootstrapGateway))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := admin.Stream(ctx, natsconn.SecuritySignalStream)
	if err != nil {
		t.Fatal(err)
	}
	if got := stream.CachedInfo().Config; got.MaxAge != 168*time.Hour || got.MaxBytes != 1<<30 {
		t.Fatalf("default stream max_age = %v, max_bytes = %d; want 168h and 1 GiB", got.MaxAge, got.MaxBytes)
	}
	cons, err := admin.Consumer(ctx, natsconn.SecuritySignalStream, natsconn.SecuritySignalConsumer)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	ci := cons.CachedInfo().Config
	if ci.Durable != natsconn.SecuritySignalConsumer || ci.DeliverSubject != "" || ci.AckPolicy != jetstream.AckExplicitPolicy ||
		ci.FilterSubject != natsconn.SecuritySignalSubjects || ci.MaxDeliver != -1 || ci.MaxAckPending != 1000 || ci.AckWait != 30*time.Second {
		t.Fatalf("security-signal-ingest = %+v; want a durable pull consumer on %s, explicit acks, ack wait 30s, max_deliver -1, max_ack_pending 1000",
			ci, natsconn.SecuritySignalSubjects)
	}
}

// TestSecuredVolumeStreamFloodLeavesContentSignalsAlone is ADR-0058 E1.20a
// (#2569) on the gateway side, against the chart's rendered config after the
// real bootstrap.sh:
//
//   - the volume stream GATEWAY_SECURITY_SIGNALS_VOLUME has its own byte
//     limit, discard new, and the bootstrap's max_age;
//   - with the volume stream full and refusing, a publish of a content signal
//     to the content stream is accepted: the two never share a limit;
//   - the gateway may publish on gateway.security.volume.v1.* and read the
//     volume stream's info, and may not create a consumer on it or pull Main's
//     volume consumer.
func TestSecuredVolumeStreamFloodLeavesContentSignalsAlone(t *testing.T) {
	s := natstest.Start(t)
	// A small byte limit so the test can fill the volume stream; the chart's
	// is 256 MiB.
	const volumeBytes = 16 * 1024
	out := s.Bootstrap(t, map[string]string{
		"NATS_SIGNALS_VOLUME_MAX_AGE":   "24h",
		"NATS_SIGNALS_VOLUME_MAX_BYTES": fmt.Sprint(volumeBytes),
	})
	if !strings.Contains(out, "GATEWAY_SECURITY_SIGNALS_VOLUME: max_age 24h") {
		t.Fatalf("the bootstrap did not print the volume stream's window:\n%s", out)
	}
	ctx := context.Background()
	op := func() context.Context {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		t.Cleanup(cancel)
		return c
	}
	nc := dialAs(t, s, natsconn.IdentityGateway)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	volume, err := js.Stream(op(), natsconn.SecuritySignalVolumeStream)
	if err != nil {
		t.Fatalf("volume stream info as the gateway: %v\nserver log:\n%s", err, s.Log())
	}
	cfg := volume.CachedInfo().Config
	if cfg.MaxAge != 24*time.Hour || cfg.Discard != jetstream.DiscardNew || cfg.Storage != jetstream.FileStorage ||
		cfg.MaxBytes != volumeBytes || len(cfg.Subjects) != 1 || cfg.Subjects[0] != natsconn.SecuritySignalVolumeSubjects {
		t.Fatalf("volume stream config = %+v; want file storage, discard new, max_age 24h, max_bytes %d on %s",
			cfg, volumeBytes, natsconn.SecuritySignalVolumeSubjects)
	}

	// Flood the volume stream with rate-limit refusals until it refuses.
	body := []byte(strings.Repeat("x", 512))
	accepted := 0
	var refused error
	for i := range 4 * volumeBytes / len(body) {
		_, err := js.Publish(op(), natsconn.SecuritySignalSubjectFor("resource.rate_limited"), body,
			jetstream.WithMsgID(fmt.Sprintf("00000000-0000-4000-8000-%012d", i)))
		if err != nil {
			refused = err
			break
		}
		accepted++
	}
	if refused == nil || accepted == 0 {
		t.Fatalf("accepted %d volume messages and no publish was refused; a full stream must refuse", accepted)
	}
	if !strings.Contains(strings.ToLower(refused.Error()), "maximum bytes") {
		t.Fatalf("the volume refusal was %v; want the stream's maximum-bytes refusal", refused)
	}

	// The content stream still takes a blocked prompt attack.
	ack, err := js.Publish(op(), natsconn.SecuritySignalSubjectFor("content.prompt_injection"), body,
		jetstream.WithMsgID("00000000-0000-4000-8000-ffffffffffff"))
	if err != nil {
		t.Fatalf("with the volume stream full, a content signal was refused: %v", err)
	}
	if ack.Stream != natsconn.SecuritySignalStream {
		t.Fatalf("the content signal was stored in %s, want %s", ack.Stream, natsconn.SecuritySignalStream)
	}
	s.RequireNoViolations(t, natsconn.IdentityGateway)

	// What the gateway must NOT do on the volume stream.
	filter := natsconn.SecuritySignalVolumeSubjects
	if _, err := js.CreateOrUpdateConsumer(op(), natsconn.SecuritySignalVolumeStream, jetstream.ConsumerConfig{Durable: "rogue", FilterSubject: filter}); err == nil {
		t.Error("the gateway created a consumer on the volume stream")
	}
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.CONSUMER.CREATE."+natsconn.SecuritySignalVolumeStream+".rogue."+filter)
	_ = nc.Publish("$JS.API.CONSUMER.MSG.NEXT."+natsconn.SecuritySignalVolumeStream+"."+natsconn.SecuritySignalVolumeConsumer, []byte(`{"batch":1}`))
	_ = nc.Flush()
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.CONSUMER.MSG.NEXT."+natsconn.SecuritySignalVolumeStream+"."+natsconn.SecuritySignalVolumeConsumer)
}

// The bootstrap's volume consumer is a durable pull consumer like the
// content stream's, filtered to the volume subjects.
func TestSecuredSecuritySignalVolumeConsumerShape(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	admin, err := jetstream.New(dialAs(t, s, natsconn.IdentityBootstrapGateway))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := admin.Stream(ctx, natsconn.SecuritySignalVolumeStream)
	if err != nil {
		t.Fatal(err)
	}
	if got := stream.CachedInfo().Config; got.MaxAge != 24*time.Hour || got.MaxBytes != 256<<20 {
		t.Fatalf("default volume stream max_age = %v, max_bytes = %d; want 24h and 256 MiB", got.MaxAge, got.MaxBytes)
	}
	cons, err := admin.Consumer(ctx, natsconn.SecuritySignalVolumeStream, natsconn.SecuritySignalVolumeConsumer)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	ci := cons.CachedInfo().Config
	if ci.Durable != natsconn.SecuritySignalVolumeConsumer || ci.DeliverSubject != "" || ci.AckPolicy != jetstream.AckExplicitPolicy ||
		ci.FilterSubject != natsconn.SecuritySignalVolumeSubjects || ci.MaxDeliver != -1 || ci.MaxAckPending != 1000 || ci.AckWait != 30*time.Second {
		t.Fatalf("security-signal-volume-ingest = %+v; want a durable pull consumer on %s, explicit acks, ack wait 30s, max_deliver -1, max_ack_pending 1000",
			ci, natsconn.SecuritySignalVolumeSubjects)
	}
}
