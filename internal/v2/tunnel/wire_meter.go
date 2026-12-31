package tunnel

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// wireMeter is a single-shot loopback TCP byte-counting relay used to measure exact
// upstream wire RX/TX bytes (including SoftEther L2 broadcasts) for a tunnel session.
type wireMeter struct {
	ln          net.Listener
	remoteAddr  string
	dialTimeout time.Duration
	rxBytes     atomic.Int64
	txBytes     atomic.Int64

	mu         sync.Mutex
	localConn  net.Conn
	remoteConn net.Conn
	closed     atomic.Bool
	closeOnce  sync.Once
}

type atomicByteCounter struct {
	dst io.Writer
	n   *atomic.Int64
}

func (c atomicByteCounter) Write(p []byte) (int, error) {
	w, err := c.dst.Write(p)
	if w > 0 {
		c.n.Add(int64(w))
	}
	return w, err
}

func startWireMeter(remoteAddr string, dialTimeout time.Duration) (*wireMeter, int, error) {
	if dialTimeout <= 0 {
		dialTimeout = 8 * time.Second
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, 0, io.ErrUnexpectedEOF
	}
	m := &wireMeter{
		ln:          ln,
		remoteAddr:  remoteAddr,
		dialTimeout: dialTimeout,
	}
	go m.serveOnce()
	return m, tcpAddr.Port, nil
}

func (m *wireMeter) serveOnce() {
	if tl, ok := m.ln.(*net.TCPListener); ok {
		_ = tl.SetDeadline(time.Now().Add(m.dialTimeout + 5*time.Second))
	}
	localConn, err := m.ln.Accept()
	_ = m.ln.Close()
	if err != nil {
		return
	}
	if m.closed.Load() {
		_ = localConn.Close()
		return
	}
	remoteConn, err := (&net.Dialer{Timeout: m.dialTimeout}).Dial("tcp", m.remoteAddr)
	if err != nil {
		_ = localConn.Close()
		return
	}

	m.mu.Lock()
	if m.closed.Load() {
		m.mu.Unlock()
		_ = localConn.Close()
		_ = remoteConn.Close()
		return
	}
	m.localConn = localConn
	m.remoteConn = remoteConn
	m.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	// Upstream -> local (wire RX from remote VPN server)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(atomicByteCounter{dst: localConn, n: &m.rxBytes}, remoteConn)
		_ = localConn.Close()
	}()
	// Local -> upstream (wire TX to remote VPN server)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(atomicByteCounter{dst: remoteConn, n: &m.txBytes}, localConn)
		_ = remoteConn.Close()
	}()
	wg.Wait()
	_ = m.Close()
}

// WireStats returns cumulative upstream wire RX and TX byte counts.
func (m *wireMeter) WireStats() (rxBytes, txBytes int64) {
	if m == nil {
		return 0, 0
	}
	return m.rxBytes.Load(), m.txBytes.Load()
}

// Close shuts down the listener and any active proxied connections idempotently.
func (m *wireMeter) Close() error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		m.closed.Store(true)
		_ = m.ln.Close()
		m.mu.Lock()
		lc := m.localConn
		rc := m.remoteConn
		m.mu.Unlock()
		if lc != nil {
			_ = lc.Close()
		}
		if rc != nil {
			_ = rc.Close()
		}
	})
	return nil
}
