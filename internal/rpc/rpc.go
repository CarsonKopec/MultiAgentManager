// Package rpc is the local client protocol between the runner and its
// clients (TUI, CLI, MCP bridge): newline-delimited JSON over an
// OS-protected Unix domain socket in the run directory (TCP loopback with a
// token is the fallback). Every connection authenticates first.
package rpc

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"crew/internal/model"
)

// Request is a client request.
type Request struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response answers a request, or pushes an event when ID is zero.
type Response struct {
	ID     int64           `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Event  *model.Event    `json:"event,omitempty"`
	Reset  bool            `json:"reset,omitempty"` // cursor expired: refetch snapshot
}

// Endpoint is written to runner.json so clients can find the runner.
type Endpoint struct {
	Network  string `json:"network"`
	Address  string `json:"address"`
	PID      int    `json:"pid"`
	Instance string `json:"instance"`
	Started  string `json:"started"`
}

// Session is an authenticated connection.
type Session struct {
	Kind  string // client | agent
	Token string
	conn  net.Conn
	wmu   sync.Mutex
	enc   *json.Encoder
}

// Send writes a response or push message.
func (s *Session) Send(r *Response) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return s.enc.Encode(r)
}

// Handler serves authenticated requests.
type Handler interface {
	// Authenticate returns the session kind for a token, or an error.
	Authenticate(token string) (string, error)
	Serve(ctx context.Context, s *Session, method string, params json.RawMessage) (any, error)
	Closed(s *Session)
}

// Server accepts connections.
type Server struct {
	ln       net.Listener
	h        Handler
	Endpoint Endpoint
	wg       sync.WaitGroup
}

// SocketPath returns the runner socket path for a run directory. Socket
// paths are limited to about 104-108 bytes, so deep directories use a short
// per-run name in the user's temp directory instead.
func SocketPath(dir string) string {
	sock := filepath.Join(dir, "runner.sock")
	if len(sock) < 100 {
		return sock
	}
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(os.TempDir(), "crew-"+hex.EncodeToString(sum[:])[:16]+".sock")
}

// Listen opens the runner socket for dir.
func Listen(dir string, h Handler) (*Server, error) {
	sock := SocketPath(dir)
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	ep := Endpoint{Network: "unix", Address: sock}
	if err != nil {
		// Fallback for systems without AF_UNIX: loopback TCP, token-authenticated.
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		ep = Endpoint{Network: "tcp", Address: ln.Addr().String()}
	} else {
		_ = os.Chmod(sock, 0o600)
	}
	return &Server{ln: ln, h: h, Endpoint: ep}, nil
}

// Serve accepts connections until ctx ends.
func (srv *Server) Serve(ctx context.Context) {
	go func() {
		<-ctx.Done()
		srv.ln.Close()
	}()
	for {
		c, err := srv.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if errors.Is(err, net.ErrClosed) {
				break
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		srv.wg.Add(1)
		go func() {
			defer srv.wg.Done()
			srv.handle(ctx, c)
		}()
	}
}

// Close stops accepting connections.
func (srv *Server) Close() {
	srv.ln.Close()
	if srv.Endpoint.Network == "unix" {
		_ = os.Remove(srv.Endpoint.Address)
	}
}

func (srv *Server) handle(ctx context.Context, c net.Conn) {
	defer c.Close()
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64<<10), 32<<20)
	s := &Session{conn: c, enc: json.NewEncoder(c)}
	// First message must authenticate within 10 seconds.
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if !sc.Scan() {
		return
	}
	var hello Request
	if json.Unmarshal(sc.Bytes(), &hello) != nil || hello.Method != "hello" {
		_ = s.Send(&Response{ID: hello.ID, Error: "authenticate first"})
		return
	}
	var hp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(hello.Params, &hp)
	kind, err := srv.h.Authenticate(hp.Token)
	if err != nil {
		_ = s.Send(&Response{ID: hello.ID, Error: "unauthorized"})
		return
	}
	s.Kind, s.Token = kind, hp.Token
	b, _ := json.Marshal(map[string]any{"kind": kind, "schema_version": model.SchemaVersion})
	_ = s.Send(&Response{ID: hello.ID, Result: b})
	_ = c.SetReadDeadline(time.Time{})
	defer srv.h.Closed(s)
	for sc.Scan() {
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = s.Send(&Response{Error: "malformed request"})
			continue
		}
		go func(req Request) {
			res, err := srv.h.Serve(ctx, s, req.Method, req.Params)
			r := &Response{ID: req.ID}
			if err != nil {
				r.Error = err.Error()
			} else if res != nil {
				r.Result, _ = json.Marshal(res)
			}
			_ = s.Send(r)
		}(req)
	}
}

// TokenEqual compares secrets in constant time.
func TokenEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ---- client -------------------------------------------------------------

// Client is a connection to a runner.
type Client struct {
	conn    net.Conn
	wmu     sync.Mutex
	next    int64
	pending sync.Map
	Events  chan *Response
	closed  chan struct{}
	once    sync.Once
	Err     error
}

// ReadEndpoint loads runner.json from a run directory.
func ReadEndpoint(runDir string) (*Endpoint, error) {
	b, err := os.ReadFile(filepath.Join(runDir, "runner.json"))
	if err != nil {
		return nil, err
	}
	var ep Endpoint
	return &ep, json.Unmarshal(b, &ep)
}

// Dial connects and authenticates with a token.
func Dial(ep *Endpoint, token string) (*Client, error) {
	conn, err := net.DialTimeout(ep.Network, ep.Address, 5*time.Second)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, Events: make(chan *Response, 4096), closed: make(chan struct{})}
	go c.read()
	var out map[string]any
	if err := c.Call("hello", map[string]any{"token": token}, &out); err != nil {
		conn.Close()
		return nil, fmt.Errorf("runner rejected the connection: %w", err)
	}
	return c, nil
}

func (c *Client) read() {
	// Only this goroutine sends on Events, so it owns closing it.
	defer close(c.Events)
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var r Response
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if r.ID != 0 {
			if ch, ok := c.pending.Load(r.ID); ok {
				ch.(chan *Response) <- &r
			}
			continue
		}
		select {
		case c.Events <- &r:
		default:
			// The client is not keeping up; signal a reset so it refetches.
			select {
			case c.Events <- &Response{Reset: true}:
			default:
			}
		}
	}
	c.Err = sc.Err()
	c.Close()
}

// Close closes the connection.
func (c *Client) Close() {
	c.once.Do(func() {
		close(c.closed)
		c.conn.Close()
	})
}

// Done is closed when the connection ends.
func (c *Client) Done() <-chan struct{} { return c.closed }

// Call performs a request and decodes the result into out.
func (c *Client) Call(method string, params any, out any) error {
	return c.CallTimeout(method, params, out, 30*time.Minute)
}

// CallTimeout performs a request with a deadline.
func (c *Client) CallTimeout(method string, params any, out any, timeout time.Duration) error {
	id := atomic.AddInt64(&c.next, 1)
	ch := make(chan *Response, 1)
	c.pending.Store(id, ch)
	defer c.pending.Delete(id)
	p, _ := json.Marshal(params)
	b, _ := json.Marshal(Request{ID: id, Method: method, Params: p})
	c.wmu.Lock()
	_, err := c.conn.Write(append(b, '\n'))
	c.wmu.Unlock()
	if err != nil {
		return err
	}
	select {
	case r := <-ch:
		if r.Error != "" {
			return errors.New(r.Error)
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-c.closed:
		return errors.New("connection to runner closed")
	case <-time.After(timeout):
		return fmt.Errorf("%s: timed out", method)
	}
}
