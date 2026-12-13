// Package hub lets an always-on crew server (crew server run) work with the
// operator's other machines. A machine links to the hub when it is on (crew
// link): it connects over SSH, says which projects it has, and then answers
// the hub's requests in the crew API's JSON-lines protocol. Work for a
// machine that is off waits in the hub's queue and runs when it links.
package hub

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"crew/internal/ids"
)

// Project is a repository on a machine.
type Project struct {
	Name string `json:"name"`
	Repo string `json:"repo"`
}

// Hello is the first line a machine sends when it links, and again when its
// projects change.
type Hello struct {
	Machine  string    `json:"machine"`
	Version  string    `json:"version"`
	Projects []Project `json:"projects"`
}

// Machine is a machine that has linked to the hub.
type Machine struct {
	Name     string    `json:"name"`
	Version  string    `json:"version"`
	Projects []Project `json:"projects"`
	LastSeen time.Time `json:"last_seen"`
	Online   bool      `json:"online"`
}

// Item is work waiting for a machine: an API call to make when it links.
type Item struct {
	ID        string            `json:"id"`
	Machine   string            `json:"machine"`
	Method    string            `json:"method"`
	Params    json.RawMessage   `json:"params"`
	Label     string            `json:"label"`            // what it is, for lists
	Origin    map[string]string `json:"origin,omitempty"` // who asked, e.g. a Discord message
	Status    string            `json:"status"`           // queued, done, failed or cancelled
	Result    json.RawMessage   `json:"result,omitempty"`
	Error     string            `json:"error,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	DoneAt    *time.Time        `json:"done_at,omitempty"`
	Seen      bool              `json:"seen,omitempty"` // the asker was told how it went
}

// Item states.
const (
	Queued    = "queued"
	Done      = "done"
	Failed    = "failed"
	Cancelled = "cancelled"
)

// ErrOffline says a machine is not linked.
var ErrOffline = errors.New("not linked")

// Hub keeps the machines and the queue, in dir.
type Hub struct {
	dir  string
	Logf func(format string, args ...any)

	mu       sync.Mutex
	machines map[string]*Machine
	links    map[string]*Link
	queue    []*Item
	draining map[string]bool
}

// Open loads the hub's machines and queue from dir.
func Open(dir string) (*Hub, error) {
	h := &Hub{dir: dir, Logf: func(string, ...any) {}, machines: map[string]*Machine{}, links: map[string]*Link{}, draining: map[string]bool{}}
	if err := readJSON(filepath.Join(dir, "machines.json"), &h.machines); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "queue.json"), &h.queue); err != nil {
		return nil, err
	}
	for _, m := range h.machines {
		m.Online = false
	}
	return h, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s is damaged: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// save writes the machines and the queue; callers hold h.mu. Finished
// items older than a week are dropped.
func (h *Hub) save() {
	cut := time.Now().Add(-7 * 24 * time.Hour)
	kept := h.queue[:0]
	for _, it := range h.queue {
		if it.Status == Queued || it.DoneAt == nil || it.DoneAt.After(cut) {
			kept = append(kept, it)
		}
	}
	h.queue = kept
	if err := writeJSON(filepath.Join(h.dir, "machines.json"), h.machines); err != nil {
		h.Logf("hub: saving machines: %v", err)
	}
	if err := writeJSON(filepath.Join(h.dir, "queue.json"), h.queue); err != nil {
		h.Logf("hub: saving the queue: %v", err)
	}
}

// SocketPath is where crew server run listens for links.
func SocketPath(dir string) string { return filepath.Join(dir, "hub.sock") }

// Listen opens the hub's socket, replacing one left by a stopped server.
func Listen(dir string) (net.Listener, error) {
	p := SocketPath(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", p, time.Second); err == nil {
		c.Close()
		return nil, errors.New("another crew server is already running")
	}
	_ = os.Remove(p)
	l, err := net.Listen("unix", p)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(p, 0o600)
	return l, nil
}

// Serve accepts links until the listener closes.
func (h *Hub) Serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go h.Attach(c)
	}
}

// Attach serves one machine's link until it ends: it reads the machine's
// hello, runs the work queued for it, and answers Call until the
// connection closes.
func (h *Hub) Attach(conn io.ReadWriteCloser) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var first struct {
		Hello   *Hello   `json:"hello"`
		Control *control `json:"control"`
	}
	if json.Unmarshal(line, &first) == nil && first.Control != nil {
		res, err := h.control(first.Control)
		out := map[string]any{"result": res}
		if err != nil {
			out = map[string]any{"error": err.Error()}
		}
		b, _ := json.Marshal(out)
		_, _ = conn.Write(append(b, '\n'))
		return
	}
	if first.Hello == nil || strings.TrimSpace(first.Hello.Machine) == "" {
		_, _ = fmt.Fprintln(conn, `{"error":"a link starts with {\"hello\":{\"machine\":…}}"}`)
		return
	}
	name := first.Hello.Machine
	l := newLink(r, conn, func(hl *Hello) { h.hello(name, hl) })
	h.mu.Lock()
	if old := h.links[name]; old != nil {
		old.Close() // the machine linked again: the newer link wins
	}
	h.links[name] = l
	h.mu.Unlock()
	h.hello(name, first.Hello)
	h.Logf("hub: %s linked", name)
	go h.Drain(name)
	<-l.Done()
	h.mu.Lock()
	if h.links[name] == l {
		delete(h.links, name)
		if m := h.machines[name]; m != nil {
			m.Online, m.LastSeen = false, time.Now().UTC()
		}
		h.save()
	}
	h.mu.Unlock()
	h.Logf("hub: %s left", name)
}

func (h *Hub) hello(name string, hl *Hello) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.machines[name]
	if m == nil {
		m = &Machine{Name: name}
		h.machines[name] = m
	}
	m.Version, m.Projects, m.LastSeen, m.Online = hl.Version, hl.Projects, time.Now().UTC(), h.links[name] != nil
	h.save()
}

// Machines lists the machines that have linked, by name.
func (h *Hub) Machines() []Machine {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Machine, 0, len(h.machines))
	for _, m := range h.machines {
		c := *m
		c.Projects = append([]Project(nil), m.Projects...)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Online says whether a machine is linked now.
func (h *Hub) Online(machine string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.links[machine] != nil
}

// Call makes an API call on a linked machine, waiting up to CallTimeout.
func (h *Hub) Call(machine, method string, params, out any) error {
	return h.CallWithin(CallTimeout, machine, method, params, out)
}

// CallWithin makes an API call on a linked machine, waiting up to d.
func (h *Hub) CallWithin(d time.Duration, machine, method string, params, out any) error {
	h.mu.Lock()
	l := h.links[machine]
	h.mu.Unlock()
	if l == nil {
		return fmt.Errorf("%s is %w", machine, ErrOffline)
	}
	return l.call(d, method, params, out)
}

// Enqueue keeps an API call for a machine until it links; if it is linked,
// the call runs now.
func (h *Hub) Enqueue(machine, method string, params any, label string, origin map[string]string) (*Item, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	it := &Item{ID: ids.New("q"), Machine: machine, Method: method, Params: raw, Label: label, Origin: origin, Status: Queued, CreatedAt: time.Now().UTC()}
	h.mu.Lock()
	h.queue = append(h.queue, it)
	h.save()
	online := h.links[machine] != nil
	h.mu.Unlock()
	if online {
		go h.Drain(machine)
	}
	return it, nil
}

// Queue lists the items, oldest first.
func (h *Hub) Queue() []Item {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Item, 0, len(h.queue))
	for _, it := range h.queue {
		out = append(out, *it)
	}
	return out
}

// Cancel drops a queued item.
func (h *Hub) Cancel(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, it := range h.queue {
		if it.ID == id || (len(id) >= 4 && strings.HasPrefix(it.ID, id)) {
			if it.Status != Queued {
				return fmt.Errorf("%s is %s already", it.ID, it.Status)
			}
			now := time.Now().UTC()
			it.Status, it.DoneAt = Cancelled, &now
			h.save()
			return nil
		}
	}
	return fmt.Errorf("nothing queued with id %s", id)
}

// MarkSeen records that whoever asked for an item was told how it went.
func (h *Hub) MarkSeen(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, it := range h.queue {
		if it.ID == id {
			it.Seen = true
		}
	}
	h.save()
}

// Drain runs a linked machine's queued items, oldest first.
func (h *Hub) Drain(machine string) {
	h.mu.Lock()
	if h.draining[machine] {
		h.mu.Unlock()
		return
	}
	h.draining[machine] = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.draining, machine)
		h.mu.Unlock()
	}()
	for {
		h.mu.Lock()
		l := h.links[machine]
		var next *Item
		for _, it := range h.queue {
			if it.Machine == machine && it.Status == Queued {
				next = it
				break
			}
		}
		h.mu.Unlock()
		if l == nil || next == nil {
			return
		}
		var res json.RawMessage
		err := l.Call(next.Method, next.Params, &res)
		select {
		case <-l.Done():
			return // the link dropped: the item stays queued
		default:
		}
		h.mu.Lock()
		now := time.Now().UTC()
		next.DoneAt = &now
		if err != nil {
			next.Status, next.Error = Failed, err.Error()
			h.Logf("hub: %s on %s failed: %v", next.Label, machine, err)
		} else {
			next.Status, next.Result = Done, res
			h.Logf("hub: ran %s on %s", next.Label, machine)
		}
		h.save()
		h.mu.Unlock()
	}
}

// ---- control: crew commands on the server asking the hub -------------------------

type control struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// EnqueueParams asks for an API call on a machine, now or when it links.
type EnqueueParams struct {
	Machine string            `json:"machine"`
	Method  string            `json:"method"`
	Params  json.RawMessage   `json:"params"`
	Label   string            `json:"label"`
	Origin  map[string]string `json:"origin,omitempty"`
}

func (h *Hub) control(c *control) (any, error) {
	var p struct {
		ID string `json:"id"`
		EnqueueParams
	}
	if len(c.Params) > 0 {
		if err := json.Unmarshal(c.Params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	switch c.Method {
	case "machines":
		return h.Machines(), nil
	case "queue":
		return h.Queue(), nil
	case "cancel":
		return nil, h.Cancel(p.ID)
	case "enqueue":
		if p.Machine == "" || p.Method == "" {
			return nil, errors.New("enqueue needs a machine and a method")
		}
		if !h.known(p.Machine) {
			return nil, fmt.Errorf("no machine named %s has linked to this server", p.Machine)
		}
		return h.Enqueue(p.Machine, p.Method, p.Params, p.Label, p.Origin)
	case "call":
		var res json.RawMessage
		err := h.Call(p.Machine, p.Method, p.Params, &res)
		return res, err
	}
	return nil, fmt.Errorf("unknown hub request %q", c.Method)
}

func (h *Hub) known(machine string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.machines[machine] != nil
}

// Ask sends one control request to the hub serving in dir: machines, queue,
// cancel {id}, enqueue (EnqueueParams) or call {machine, method, params}.
func Ask(dir, method string, params, out any) error {
	c, err := net.DialTimeout("unix", SocketPath(dir), 3*time.Second)
	if err != nil {
		return errors.New("the crew server is not running here (start it with: crew server run, or systemctl start crew)")
	}
	defer c.Close()
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"control": control{Method: method, Params: raw}})
	if _, err := c.Write(append(b, '\n')); err != nil {
		return err
	}
	_ = c.SetReadDeadline(time.Now().Add(CallTimeout + 10*time.Second))
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("the crew server did not answer: %w", err)
	}
	var res struct {
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(line, &res); err != nil {
		return err
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	if out != nil && len(res.Result) > 0 {
		return json.Unmarshal(res.Result, out)
	}
	return nil
}

// ---- the link: the crew API protocol, the hub asking --------------------------

// Link is the hub's end of a machine's connection: it sends API requests
// and matches the answers.
type Link struct {
	w       io.Writer
	closer  io.Closer
	wmu     sync.Mutex
	mu      sync.Mutex
	next    int64
	pending map[int64]chan reply
	done    chan struct{}
	once    sync.Once
}

type reply struct {
	result json.RawMessage
	err    error
}

// CallTimeout bounds one call; starting a session can take a while.
var CallTimeout = 5 * time.Minute

func newLink(r *bufio.Reader, wc io.WriteCloser, hello func(*Hello)) *Link {
	l := &Link{w: wc, closer: wc, pending: map[int64]chan reply{}, done: make(chan struct{})}
	go func() {
		defer l.Close()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 64<<20)
		for sc.Scan() {
			var msg struct {
				ID     int64           `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *string         `json:"error"`
				Hello  *Hello          `json:"hello"`
			}
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			if msg.Hello != nil {
				hello(msg.Hello)
				continue
			}
			l.mu.Lock()
			ch := l.pending[msg.ID]
			delete(l.pending, msg.ID)
			l.mu.Unlock()
			if ch == nil {
				continue
			}
			if msg.Error != nil {
				ch <- reply{err: errors.New(*msg.Error)}
			} else {
				ch <- reply{result: msg.Result}
			}
		}
	}()
	return l
}

// Done is closed when the link ends.
func (l *Link) Done() <-chan struct{} { return l.done }

// Close ends the link; calls in flight fail.
func (l *Link) Close() {
	l.once.Do(func() {
		close(l.done)
		_ = l.closer.Close()
	})
}

// Call sends one request and waits up to CallTimeout for its answer.
func (l *Link) Call(method string, params, out any) error {
	return l.call(CallTimeout, method, params, out)
}

func (l *Link) call(d time.Duration, method string, params, out any) error {
	raw, ok := params.(json.RawMessage)
	if !ok {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	ch := make(chan reply, 1)
	l.mu.Lock()
	l.next++
	id := l.next
	l.pending[id] = ch
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.pending, id)
		l.mu.Unlock()
	}()
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": raw})
	l.wmu.Lock()
	_, err := l.w.Write(append(b, '\n'))
	l.wmu.Unlock()
	if err != nil {
		l.Close()
		return fmt.Errorf("the link dropped: %w", err)
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return r.err
		}
		if out != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, out)
		}
		return nil
	case <-l.done:
		return errors.New("the link dropped")
	case <-time.After(d):
		return fmt.Errorf("%s did not answer within %s", method, d)
	}
}

// ---- the machine's end -----------------------------------------------------------

// Answer serves the hub's requests on a machine: it sends the hello, then
// answers each request with handle until the connection ends. Requests are
// answered concurrently. hellos delivers later hellos (projects changed).
func Answer(r io.Reader, w io.Writer, hello Hello, hellos <-chan Hello, handle func(method string, params json.RawMessage) (any, error)) error {
	var wmu sync.Mutex
	send := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		wmu.Lock()
		defer wmu.Unlock()
		_, err = w.Write(append(b, '\n'))
		return err
	}
	if err := send(map[string]any{"hello": hello}); err != nil {
		return err
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case hl, ok := <-hellos:
				if !ok {
					return
				}
				_ = send(map[string]any{"hello": hl})
			case <-stop:
				return
			}
		}
	}()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	var wg sync.WaitGroup
	for sc.Scan() {
		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Error  string          `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		if req.Method == "" {
			if req.Error != "" {
				return errors.New(req.Error) // the hub refused the link
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := handle(req.Method, req.Params)
			out := map[string]any{"id": req.ID}
			if err != nil {
				out["error"] = err.Error()
			} else {
				out["result"] = res
			}
			_ = send(out)
		}()
	}
	wg.Wait()
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}
