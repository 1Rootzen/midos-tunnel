package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func getProbe(t *testing.T, addr string) probeDoc {
	t.Helper()
	c := http.Client{Timeout: 30 * time.Second}
	r, err := c.Get("http://" + addr + "/probe")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var d probeDoc
	if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

// A reverse tunnel with no service behind it at all still proves that data
// passes, on every carrier.
func TestProbeReverseTunnel(t *testing.T) {
	psk := "a-sufficiently-long-test-psk"
	carrier, local, stat := freePort(t), freePort(t), freePort(t)
	ports := []string{fmt.Sprintf("%d:9", local)}
	cli := &Config{Mode: "client", Reverse: true, PSK: psk, ServerName: "www.example.com", MuxVersion: 2,
		Listen: fmt.Sprintf("127.0.0.1:%d", carrier), Ports: ports, StatsListen: fmt.Sprintf("127.0.0.1:%d", stat)}
	go func() { _ = runClient(cli) }()
	time.Sleep(200 * time.Millisecond)
	srv := &Config{Mode: "server", Reverse: true, PSK: psk, Transport: "tls", Server: fmt.Sprintf("127.0.0.1:%d", carrier),
		ServerName: "www.example.com", Fingerprint: "chrome", Insecure: true, Carriers: 3, MuxVersion: 2, Ports: []string{"9"}}
	go func() { _ = runServer(srv) }()

	var d probeDoc
	for i := 0; i < 40; i++ {
		if d = getProbe(t, cli.StatsListen); d.OK && d.Carriers >= 3 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("probe did not pass: %+v", d)
}

type pipeEnd struct{ net.Conn }

func TestProbeStreamAgainstEachKindOfPeer(t *testing.T) {
	run := func(peer func(net.Conn)) error {
		a, b := net.Pipe()
		go func() { defer b.Close(); peer(b) }()
		defer a.Close()
		return probeStream(pipeEnd{a})
	}
	if err := run(func(c net.Conn) {
		kind, _, _, err := readStreamOpen(c)
		if err != nil || kind != kindProbe {
			t.Errorf("opening read as kind %d, %v", kind, err)
			return
		}
		answerProbe(c)
	}); err != nil {
		t.Errorf("a good peer: %v", err)
	}
	// an older release reads 7 bytes, sees an unknown family and closes
	if err := run(func(c net.Conn) { _, _ = io.ReadFull(c, make([]byte, 7)) }); err != errProbeUnsupported {
		t.Errorf("an old peer: %v, want unsupported", err)
	}
	// a filter that drops the flow half way must never pass
	if err := run(func(c net.Conn) {
		_, _, _, _ = readStreamOpen(c)
		_, _ = io.CopyN(io.Discard, c, 8+probeUp)
		_, _ = c.Write(make([]byte, 5000))
	}); err == nil || err == errProbeUnsupported {
		t.Errorf("a cut flow: %v, want a failure", err)
	}
}
