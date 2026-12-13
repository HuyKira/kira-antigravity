package server

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"kira-antigravity/internal/antigravity"
)

// LoadDualTLSConfig ensures local loopback TLS material exists under cfgDir
// and returns a TLS config advertising both HTTP/2 ("h2") and HTTP/1.1.
func LoadDualTLSConfig(cfgDir string) (*tls.Config, antigravity.LocalCertPaths, error) {
	paths, err := antigravity.EnsureLocalCerts(antigravity.DefaultCertsDir(cfgDir))
	if err != nil {
		return nil, antigravity.LocalCertPaths{}, err
	}
	cert, err := tls.LoadX509KeyPair(paths.ServerCert, paths.ServerKey)
	if err != nil {
		return nil, paths, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"h2", "http/1.1"},
	}, paths, nil
}

type acceptResult struct {
	conn net.Conn
	err  error
}

// dualListener multiplexes plain HTTP and TLS (including HTTP/2 / gRPC) on a
// single TCP listener by peeking the first byte of each incoming connection.
type dualListener struct {
	net.Listener
	tlsCfg *tls.Config
	ch     chan acceptResult
	done   chan struct{}
	once   sync.Once
}

// WrapDualListener wraps ln so incoming TLS connections (first byte 0x16) are
// wrapped in *tls.Conn while plain HTTP connections pass through untouched.
// Peeking runs per connection so a slow client never stalls Accept().
func WrapDualListener(ln net.Listener, tlsCfg *tls.Config) net.Listener {
	if tlsCfg == nil {
		return ln
	}
	dl := &dualListener{
		Listener: ln,
		tlsCfg:   tlsCfg,
		ch:       make(chan acceptResult, 32),
		done:     make(chan struct{}),
	}
	go dl.acceptLoop()
	return dl
}

func (dl *dualListener) acceptLoop() {
	for {
		c, err := dl.Listener.Accept()
		if err != nil {
			select {
			case dl.ch <- acceptResult{err: err}:
			case <-dl.done:
			}
			return
		}
		go dl.sniffAndDispatch(c)
	}
}

func (dl *dualListener) sniffAndDispatch(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var first [1]byte
	n, err := io.ReadFull(c, first[:])
	_ = c.SetReadDeadline(time.Time{})
	if err != nil || n != 1 {
		_ = c.Close()
		return
	}
	wrapped := net.Conn(&prefixedConn{Conn: c, first: first[0], unread: true})
	if first[0] == 0x16 {
		wrapped = tls.Server(wrapped, dl.tlsCfg)
	}
	select {
	case dl.ch <- acceptResult{conn: wrapped}:
	case <-dl.done:
		_ = wrapped.Close()
	}
}

func (dl *dualListener) Accept() (net.Conn, error) {
	select {
	case res := <-dl.ch:
		return res.conn, res.err
	case <-dl.done:
		return nil, errors.New("listener closed")
	}
}

func (dl *dualListener) Close() error {
	dl.once.Do(func() {
		close(dl.done)
	})
	return dl.Listener.Close()
}

type prefixedConn struct {
	net.Conn
	first  byte
	unread bool
}

func (p *prefixedConn) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if p.unread {
		b[0] = p.first
		p.unread = false
		return 1, nil
	}
	return p.Conn.Read(b)
}
