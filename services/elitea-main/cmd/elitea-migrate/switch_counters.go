package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

const (
	switchGatewayNATSURLEnv = "GATEWAY_NATS_URL"
	switchGatewayNATSPrefix = "GATEWAY"

	// budgetStream is the counter stream of the gateway, and incrHeader the NATS 2.12
	// atomic increment (the same names as services/elitea-llm-gateway/internal/infra/nats).
	budgetStream = "GATEWAY_BUDGET"
	incrHeader   = "Nats-Incr"

	switchNATSOp = 5 * time.Second
	// switchNATSList is the time for the paged read of all counter subjects.
	switchNATSList = 5 * time.Minute
)

// errCountersUnchecked refuses a start that could lose budget counters: the
// counters of every project are named by its number, and the switch copies them
// to the names with the GUIDs.
var errCountersUnchecked = errors.New("the budget counters are not checked: set " + switchGatewayNATSURLEnv +
	" (with the gateway's NATS client files, GATEWAY_NATS_TLS_CA_FILE, GATEWAY_NATS_TLS_CERT_FILE and GATEWAY_NATS_TLS_KEY_FILE) so the switch can copy them, or give -no-budget-counters when the gateway keeps none")

// switchBudgetCounters is the counter stream of the gateway for the switch. It
// is nil when the operator says that no counter exists. The returned close
// function is always safe to call. The command connects with the identity of
// the gateway, because only that identity may read and increment the stream.
func switchBudgetCounters(attestNone bool) (guidswitch.BudgetCounters, func(), error) {
	url := os.Getenv(switchGatewayNATSURLEnv)
	if url == "" {
		if attestNone {
			return nil, func() {}, nil
		}
		return nil, func() {}, errCountersUnchecked
	}
	material, err := natsconn.FromEnv(switchGatewayNATSPrefix, os.LookupEnv)
	if err != nil {
		return nil, func() {}, err
	}
	if err := material.CheckURL(url); err != nil {
		return nil, func() {}, fmt.Errorf("%s: %w", switchGatewayNATSURLEnv, err)
	}
	if err := material.Check(); err != nil {
		return nil, func() {}, err
	}
	opts := []nats.Option{
		nats.Name("elitea-migrate-switch"),
		nats.Timeout(switchNATSOp),
		nats.CustomInboxPrefix(natsconn.InboxPrefix(natsconn.IdentityGateway)),
	}
	if material.Enabled() {
		opts = append(opts,
			nats.Secure(natsconn.BaseTLSConfig()),
			nats.ClientTLSConfig(material.ClientCertificate, material.RootCAs),
		)
	}
	conn, err := nats.Connect(url, opts...)
	if err != nil {
		// The URL is not echoed: CheckURL refused credentials in it, and the
		// variable's name is enough to find it.
		return nil, func() {}, fmt.Errorf("connect %s: %w", switchGatewayNATSURLEnv, err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, func() {}, err
	}
	stream, err := js.Stream(context.Background(), budgetStream)
	if err != nil {
		conn.Close()
		return nil, func() {}, fmt.Errorf("the stream %s: %w", budgetStream, err)
	}
	return natsBudgetCounters{js: js, stream: stream}, conn.Close, nil
}

type natsBudgetCounters struct {
	js     jetstream.JetStream
	stream jetstream.Stream
}

func (c natsBudgetCounters) List(ctx context.Context) ([]guidswitch.BudgetCounter, error) {
	// Info pages the subject list itself (nats.go 1.56, stream.go: it asks again
	// with an offset until all subjects are read), so it gets its own, longer
	// timeout. Each read of one counter has its own timeout in Total, so a stream
	// with very many subjects does not run into one limit for the whole list.
	infoCtx, cancel := context.WithTimeout(ctx, switchNATSList)
	info, err := c.stream.Info(infoCtx, jetstream.WithSubjectFilter(guidswitch.BudgetCounterRoot+".>"))
	cancel()
	if err != nil {
		return nil, err
	}
	out := make([]guidswitch.BudgetCounter, 0, len(info.State.Subjects))
	for subject := range info.State.Subjects {
		total, found, err := c.Total(ctx, subject)
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, guidswitch.BudgetCounter{Subject: subject, Total: total})
		}
	}
	return out, nil
}

func (c natsBudgetCounters) Total(ctx context.Context, subject string) (int64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, switchNATSOp)
	defer cancel()
	raw, err := c.stream.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return 0, false, nil
		}
		return 0, false, err
	}
	total, err := counterTotal(raw.Data)
	return total, err == nil, err
}

func (c natsBudgetCounters) Add(ctx context.Context, subject, eventID string, delta int64) error {
	ctx, cancel := context.WithTimeout(ctx, switchNATSOp)
	defer cancel()
	ack, err := c.js.PublishMsg(ctx, &nats.Msg{
		Subject: subject,
		Header:  nats.Header{incrHeader: []string{strconv.FormatInt(delta, 10)}, jetstream.MsgIDHeader: []string{eventID}},
	})
	if err != nil {
		return err
	}
	if ack.Duplicate {
		return nil
	}
	if _, err := strconv.ParseInt(ack.Value, 10, 64); err != nil {
		return fmt.Errorf("the counter stream answered %q, which is not a total: is %s a counter stream?", ack.Value, budgetStream)
	}
	return nil
}

// counterTotal reads the total of a counter-stream message. NATS 2.12 stores it as
// {"val":"<decimal>"}; a bare decimal is read too (the gateway accepts both).
func counterTotal(data []byte) (int64, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if total, err := strconv.ParseInt(string(data), 10, 64); err == nil {
		return total, nil
	}
	var body struct {
		Val string `json:"val"`
	}
	if err := json.Unmarshal(data, &body); err == nil && body.Val != "" {
		total, err := strconv.ParseInt(body.Val, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("a budget counter holds a value that is not an integer")
		}
		return total, nil
	}
	return 0, fmt.Errorf("a budget counter holds neither a number nor {\"val\":\"N\"}")
}

// Purge removes the counter of one subject. A subject that does not exist is not
// an error. The identity of the gateway owns the stream.
func (c natsBudgetCounters) Purge(ctx context.Context, subject string) error {
	ctx, cancel := context.WithTimeout(ctx, switchNATSOp)
	defer cancel()
	return c.stream.Purge(ctx, jetstream.WithPurgeSubject(subject))
}
