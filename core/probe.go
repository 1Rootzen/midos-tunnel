package main

// The data probe: does this tunnel really carry traffic?
//
// On some filtered routes a connection opens, completes its handshake and is
// then silently dropped after a handful of packets, so a tunnel can look
// connected while nothing gets through. The probe answers the real question.
// It opens a stream on every carrier, pushes a payload each way that is far
// larger than what such a filter lets slip by, and reports what came back. It
// needs no service behind the tunnel: the other end answers by itself.
//
// On the wire a probe opens like a stream that carries a user's address
// (proxyproto.go), with port 0 and a family no address has:
//
//	0x0000 | 0x0000 | 0x0000 | 'P' | 4-byte upload size | 4-byte download size
//
// A peer too old to know it closes the stream, which is reported as
// "unsupported" and not as a broken tunnel.

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	famProbe     = 'P'
	probeUp      = 64 << 10
	probeDown    = 256 << 10
	probeMax     = 1 << 20 // what a peer may ask this side to send or swallow
	probeTimeout = 12 * time.Second
)

var errProbeUnsupported = errors.New("unsupported")

// endlessZeros yields zeros without end.
type endlessZeros struct{}

func (endlessZeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// answerProbe is the far end of a probe: swallow the upload, send the download.
func answerProbe(st io.ReadWriter) {
	var b [8]byte
	if _, err := io.ReadFull(st, b[:]); err != nil {
		return
	}
	up, down := binary.BigEndian.Uint32(b[:4]), binary.BigEndian.Uint32(b[4:])
	if up > probeMax || down > probeMax {
		return
	}
	if _, err := io.CopyN(io.Discard, st, int64(up)); err != nil {
		return
	}
	_, _ = io.CopyN(st, endlessZeros{}, int64(down))
}

// probeStream runs one probe on an open stream.
func probeStream(st interface {
	io.ReadWriter
	SetDeadline(time.Time) error
}) error {
	_ = st.SetDeadline(time.Now().Add(probeTimeout))
	open := append(make([]byte, 0, 15), 0, 0, 0, 0, 0, 0, famProbe)
	open = binary.BigEndian.AppendUint32(open, probeUp)
	open = binary.BigEndian.AppendUint32(open, probeDown)
	_, err := st.Write(open)
	if err == nil {
		_, err = io.CopyN(st, endlessZeros{}, probeUp)
	}
	if err != nil {
		// the peer closed the stream on us: it does not know probes
		if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.EOF) {
			return errProbeUnsupported
		}
		return err
	}
	n, err := io.CopyN(io.Discard, st, probeDown)
	if n == 0 && errors.Is(err, io.EOF) {
		return errProbeUnsupported
	}
	return err
}

type probeDoc struct {
	OK       bool   `json:"ok"`
	Carriers int    `json:"carriers"` // carriers connected when it ran
	Passed   int    `json:"passed"`   // probes that came back whole
	Tried    int    `json:"tried"`
	Ms       int64  `json:"ms"` // how long the slowest took
	Error    string `json:"error,omitempty"`
}

// live counts the pool's connected carriers.
func (p *carrierPool) live() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, list := range [][]*session{p.slots, p.accepted} {
		for _, s := range list {
			if s != nil && !s.IsClosed() {
				n++
			}
		}
	}
	return n
}

// probe runs one probe per connected carrier, all at once. Streams go round
// the carriers in turn, so each carrier gets its own.
func (p *carrierPool) probe() probeDoc {
	d := probeDoc{Carriers: p.live()}
	if d.Carriers == 0 {
		d.Error = "no carrier"
		return d
	}
	d.Tried = min(d.Carriers, 8)
	start := time.Now()
	errs := make([]error, d.Tried)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := p.stream()
			if err == nil {
				err = probeStream(st)
				_ = st.Close()
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	d.Ms = time.Since(start).Milliseconds()
	for _, err := range errs {
		if err == nil {
			d.Passed++
		} else if d.Error == "" || errors.Is(err, errProbeUnsupported) {
			d.Error = err.Error()
		}
	}
	d.OK = d.Passed == d.Tried
	return d
}

// probePool is the pool of a running user side, for the status endpoint.
var probePool atomic.Pointer[carrierPool]
var probeMu sync.Mutex // one probe run at a time

func handleProbe(w http.ResponseWriter, _ *http.Request) {
	p := probePool.Load()
	if p == nil {
		http.Error(w, "this side does not open streams", http.StatusNotFound)
		return
	}
	probeMu.Lock()
	defer probeMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p.probe())
}
