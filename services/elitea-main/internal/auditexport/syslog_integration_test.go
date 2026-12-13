package auditexport

// The syslog sink against a real syslog-ng (ADR-0058 E4.5, issue 2392).
// The container is started by a step of .github/workflows/ci-go.yml from
// testdata/syslog-ng/syslog-ng.conf: it receives RFC 5425 on 6514, parses
// RFC 5424 and the CEF line, and writes each record as one JSON line to a
// file this test reads. Its address, CA and output file come from:
//
//	ELITEA_TEST_SYSLOG_ADDR      host:port of the TLS listener
//	ELITEA_TEST_SYSLOG_CA_FILE   the PEM certificate the receiver serves
//	ELITEA_TEST_SYSLOG_OUT_FILE  the records file
//	ELITEA_TEST_SYSLOG_CONTAINER the container name (to kill connections)
//
// ELITEA_REQUIRE_SYSLOG_TEST=1 turns a missing receiver into a failure; a
// run without one skips, and scripts/go/declared-skips.txt declares it.

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type syslogNG struct {
	addr, out, container string
	roots                *x509.CertPool
}

func requireSyslogNG(t *testing.T) syslogNG {
	t.Helper()
	r := syslogNG{addr: os.Getenv("ELITEA_TEST_SYSLOG_ADDR"), out: os.Getenv("ELITEA_TEST_SYSLOG_OUT_FILE"),
		container: os.Getenv("ELITEA_TEST_SYSLOG_CONTAINER")}
	ca := os.Getenv("ELITEA_TEST_SYSLOG_CA_FILE")
	if r.addr == "" || r.out == "" || ca == "" {
		if os.Getenv("ELITEA_REQUIRE_SYSLOG_TEST") == "1" {
			t.Fatal("ELITEA_REQUIRE_SYSLOG_TEST is set and the syslog-ng receiver is not (ELITEA_TEST_SYSLOG_ADDR, _CA_FILE, _OUT_FILE)")
		}
		t.Skip("no syslog-ng receiver: set ELITEA_TEST_SYSLOG_ADDR, ELITEA_TEST_SYSLOG_CA_FILE and ELITEA_TEST_SYSLOG_OUT_FILE")
	}
	pool, err := loadCAFile(ca)
	if err != nil {
		t.Fatal(err)
	}
	r.roots = pool
	return r
}

// records reads every parsed record.
func (r syslogNG) records(t *testing.T) []map[string]string {
	t.Helper()
	f, err := os.Open(r.out)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []map[string]string
	br := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// The end, or a last line without its line feed that is still
			// being written: the caller polls again (waitFor), so it is
			// read then.
			break
		}
		if err != nil {
			t.Fatalf("read the syslog-ng records: %v", err)
		}
		var nested map[string]any
		if err := json.Unmarshal(line, &nested); err != nil {
			t.Fatalf("syslog-ng wrote a line that is not JSON: %v", err)
		}
		flat := map[string]string{}
		flatten("", nested, flat)
		out = append(out, flat)
	}
	return out
}

func flatten(prefix string, v any, out map[string]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flatten(key, child, out)
		}
	case string:
		out[prefix] = x
	default:
		out[prefix] = fmt.Sprint(x)
	}
}

// byEventID answers the records whose structured data names the event.
func byEventID(records []map[string]string, sdID string) map[string][]map[string]string {
	out := map[string][]map[string]string{}
	key := "_SDATA." + sdID + ".event_id"
	for _, rec := range records {
		if id := rec[key]; id != "" {
			out[id] = append(out[id], rec)
		}
	}
	return out
}

func (r syslogNG) sink(t *testing.T, format string, options map[string]any) *SyslogSink {
	t.Helper()
	if options == nil {
		options = map[string]any{}
	}
	options[OptionServerName] = "syslog-ng.test"
	opts, err := syslogOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	dialer, err := guardedDialer([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSyslogSink(SyslogConfig{Target: "syslog+tls://" + r.addr, Format: format, Options: opts, Dial: dialer.DialContext, RootCAs: r.roots})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

func (r syslogNG) waitFor(t *testing.T, ids []string, sdID string) map[string][]map[string]string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		got := byEventID(r.records(t), sdID)
		missing := 0
		for _, id := range ids {
			if len(got[id]) == 0 {
				missing++
			}
		}
		if missing == 0 {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("syslog-ng has %d of %d events", len(ids)-missing, len(ids))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func uniqueEvents(t *testing.T, n int) []Event {
	t.Helper()
	base := int(time.Now().UnixNano() % 1_000_000_000)
	return testEvents(n, base)
}

// Both formats are received and parsed: the structured data, and for cef
// the header and the documented extensions; for json the envelope.
func TestSyslogNGParsesBothFormats(t *testing.T) {
	r := requireSyslogNG(t)
	for _, format := range []string{FormatCEF, FormatJSON} {
		s := r.sink(t, format, nil)
		events := uniqueEvents(t, 3)
		events[1].Action = "Grüße 日本 🔐" // multibyte: the octet count is in bytes
		if err := s.Send(context.Background(), events); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		ids := make([]string, len(events))
		for i, e := range events {
			ids[i] = e.EventID
		}
		got := r.waitFor(t, ids, DefaultStructuredDataID)
		for _, e := range events {
			recs := got[e.EventID]
			if len(recs) != 1 {
				t.Fatalf("%s: event %s has %d records", format, e.EventID, len(recs))
			}
			rec := recs[0]
			if rec["_SDATA."+DefaultStructuredDataID+".source"] != string(e.Source) || rec["MSGID"] != string(e.Source) {
				t.Fatalf("%s: record %v", format, rec)
			}
			switch format {
			case FormatCEF:
				if rec["cef.vendor"] != "Elitea" || rec["cef.ext.externalId"] != e.EventID || rec["cef.ext.act"] != e.Action {
					t.Fatalf("cef: record %v", rec)
				}
			case FormatJSON:
				msg := strings.TrimPrefix(rec["MESSAGE"], utf8BOM)
				var back Event
				if err := json.Unmarshal([]byte(msg), &back); err != nil || back.EventID != e.EventID || back.Action != e.Action {
					t.Fatalf("json: message %q: %v", msg, err)
				}
			}
		}
	}
}

// Hostile field values: syslog-ng parses one record per event with the
// documented fields and no forged field.
func TestSyslogNGParsesOneRecordPerHostileEvent(t *testing.T) {
	r := requireSyslogNG(t)
	for _, format := range []string{FormatCEF, FormatJSON} {
		s := r.sink(t, format, nil)
		events := uniqueEvents(t, len(hostileValues))
		names := make([]string, 0, len(hostileValues))
		i := 0
		for name, v := range hostileValues {
			events[i].Action, events[i].Actor.ID = v, v
			names = append(names, name)
			i++
		}
		if err := s.Send(context.Background(), events); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		ids := make([]string, len(events))
		for i, e := range events {
			ids[i] = e.EventID
		}
		got := r.waitFor(t, ids, DefaultStructuredDataID)
		for i, e := range events {
			recs := got[e.EventID]
			if len(recs) != 1 {
				t.Fatalf("%s/%s: %d records", format, names[i], len(recs))
			}
			rec := recs[0]
			for k := range rec {
				if strings.Contains(k, "forged") {
					t.Fatalf("%s/%s: a forged field %s in %v", format, names[i], k, rec)
				}
			}
			if rec["HOST"] != DefaultSyslogHost || rec["PROGRAM"] != DefaultSyslogApp {
				t.Fatalf("%s/%s: the header was forged: %v", format, names[i], rec)
			}
			if format == FormatCEF {
				want := strings.NewReplacer("\n", "\n", "\r", "\r").Replace(dropControls(events[i].Action))
				if got := unescapeCEF(rec["cef.ext.act"]); got != want || rec["cef.ext.externalId"] != e.EventID {
					t.Fatalf("cef/%s: act %q want %q (%v)", names[i], got, want, rec)
				}
				if rec["cef.vendor"] != "Elitea" || rec["cef.severity"] != "1" {
					t.Fatalf("cef/%s: the header was forged: %v", names[i], rec)
				}
			}
		}
		// No record that names no event of the batch arrived: a forged
		// second record has no event_id of ours.
		for _, rec := range r.records(t) {
			if strings.Contains(rec["MESSAGE"], "forged record") && rec["_SDATA."+DefaultStructuredDataID+".event_id"] == "" {
				t.Fatalf("%s: a forged record %v", format, rec)
			}
		}
	}
}

// unescapeCEF reads the escapes the CEF writer writes in an extension
// value (syslog-ng's kv-parser keeps them).
func unescapeCEF(v string) string {
	return strings.NewReplacer(`\=`, "=", `\\`, `\`, `\n`, "\n", `\r`, "\r").Replace(v)
}

// After a forced disconnect from the container side, inside the user
// timeout, the receiver has every event (with duplicates).
func TestSyslogNGHasEveryEventAfterAForcedDisconnect(t *testing.T) {
	r := requireSyslogNG(t)
	if r.container == "" {
		if os.Getenv("ELITEA_REQUIRE_SYSLOG_TEST") == "1" {
			t.Fatal("ELITEA_TEST_SYSLOG_CONTAINER is not set")
		}
		t.Skip("no container to restart")
	}
	s := r.sink(t, FormatCEF, nil)
	ctx := context.Background()
	before := uniqueEvents(t, 20)
	if err := s.Send(ctx, before); err != nil {
		t.Fatal(err)
	}
	// Kill the connection from the receiver's side: restart syslog-ng.
	engine := os.Getenv("ELITEA_TEST_SYSLOG_ENGINE")
	if engine == "" {
		engine = "docker"
	}
	if out, err := exec.Command(engine, "restart", "-t", "0", r.container).CombinedOutput(); err != nil {
		t.Fatalf("restart the receiver: %v: %s", err, out)
	}
	after := uniqueEvents(t, 20)
	for i := range after {
		after[i].Action = "after"
	}
	all := append(append([]Event(nil), before...), after...)
	pending := after
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := s.Send(ctx, pending)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sink did not reconnect: %v", err)
		}
		// Not yet listening, or a write that found the old connection dead:
		// the next Send reconnects and replays.
		time.Sleep(200 * time.Millisecond)
		pending = pending[settledCount(err, len(pending)):]
	}
	ids := make([]string, 0, len(all))
	for _, e := range all {
		ids = append(ids, e.EventID)
	}
	got := r.waitFor(t, ids, DefaultStructuredDataID)
	dups := 0
	for _, id := range ids {
		dups += len(got[id]) - 1
	}
	t.Logf("%d events, %d duplicates after the reconnect", len(ids), dups)
}
