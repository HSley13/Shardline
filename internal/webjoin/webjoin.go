// Package webjoin carries a worker's gRPC connection inside a WebSocket, so a
// worker anywhere on the internet can join a coordinator that is reachable
// only through its web dashboard (for example behind a Cloudflare tunnel,
// which forwards WebSockets but not raw gRPC). The coordinator serves its
// usual gRPC service on a Listener fed by the dashboard's /join route; the
// worker dials with Dialer. Authentication is the coordinator's join code,
// checked in the worker's Hello as for any other worker.
package webjoin

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/net/websocket"
)

// Path is where the dashboard serves the join endpoint.
const Path = "/join"

// MaxConns bounds how many workers can be joined over the web at once.
const MaxConns = 16

// Listener is a net.Listener whose connections arrive as WebSockets through
// ServeHTTP. A gRPC server can Serve it like a TCP listener.
type Listener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	slots  chan struct{}
	ws     websocket.Server
}

func NewListener() *Listener {
	l := &Listener{conns: make(chan net.Conn), closed: make(chan struct{}), slots: make(chan struct{}, MaxConns)}
	l.ws = websocket.Server{
		// Workers are not browsers: there is no page origin to check.
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   l.handle,
	}
	return l
}

// ServeHTTP upgrades the request to a WebSocket and hands it to Accept.
func (l *Listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	select {
	case l.slots <- struct{}{}:
	default:
		http.Error(w, "too many workers joined over the web", http.StatusServiceUnavailable)
		return
	}
	defer func() { <-l.slots }()
	l.ws.ServeHTTP(w, r)
}

func (l *Listener) handle(ws *websocket.Conn) {
	ws.PayloadType = websocket.BinaryFrame
	c := &conn{Conn: ws, done: make(chan struct{})}
	select {
	case l.conns <- c:
	case <-l.closed:
		return
	}
	// The WebSocket lives as long as this handler; wait for gRPC to close it.
	select {
	case <-c.done:
	case <-l.closed:
	}
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *Listener) Addr() net.Addr { return addr{} }

type addr struct{}

func (addr) Network() string { return "websocket" }
func (addr) String() string  { return Path }

// conn reports its own closing, so the handler can return.
type conn struct {
	*websocket.Conn
	done chan struct{}
	once sync.Once
}

func (c *conn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// IsURL reports whether a coordinator address is a web address to join
// through (https://, http://, wss:// or ws://) rather than host:port.
func IsURL(addr string) bool {
	for _, p := range []string{"https://", "http://", "wss://", "ws://"} {
		if strings.HasPrefix(addr, p) {
			return true
		}
	}
	return false
}

// Dialer returns a gRPC context dialer that opens a WebSocket to the join
// endpoint of the dashboard at base (e.g. https://shardline.example.org).
func Dialer(base string) (func(context.Context, string) (net.Conn, error), error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	origin := *u
	switch u.Scheme {
	case "https", "wss":
		u.Scheme, origin.Scheme = "wss", "https"
	case "http", "ws":
		u.Scheme, origin.Scheme = "ws", "http"
	default:
		return nil, errors.New("join address must start with https:// or http://")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = Path
	}
	origin.Path = "/"
	cfg, err := websocket.NewConfig(u.String(), origin.String())
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, _ string) (net.Conn, error) {
		ws, err := cfg.DialContext(ctx)
		if err != nil {
			return nil, err
		}
		ws.PayloadType = websocket.BinaryFrame
		return ws, nil
	}, nil
}
