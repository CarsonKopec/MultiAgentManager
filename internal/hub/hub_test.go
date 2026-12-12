package hub

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// machine links a fake PC to h and answers with handle; close ends the link.
func machine(t *testing.T, h *Hub, name string, projects []Project, handle func(string, json.RawMessage) (any, error)) (stop func(), hellos chan Hello) {
	t.Helper()
	hubEnd, pcEnd := net.Pipe()
	go h.Attach(hubEnd)
	hellos = make(chan Hello, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Answer(pcEnd, pcEnd, Hello{Machine: name, Version: "test", Projects: projects}, hellos, handle)
	}()
	return func() { pcEnd.Close(); <-done }, hellos
}

func TestQueuedWorkRunsWhenTheMachineLinks(t *testing.T) {
	dir := t.TempDir()
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	it, err := h.Enqueue("pc", "start_session", map[string]string{"repo": "C:/code/app", "message": "update deps"}, "session in app", map[string]string{"discord_channel": "42"})
	if err != nil {
		t.Fatal(err)
	}
	if h.Online("pc") || it.Status != Queued {
		t.Fatalf("online %v, status %s", h.Online("pc"), it.Status)
	}
	if err := h.Call("pc", "runs", nil, nil); !errors.Is(err, ErrOffline) {
		t.Fatalf("call to an offline machine: %v", err)
	}

	// The queue outlives the server.
	h, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	stop, hellos := machine(t, h, "pc", []Project{{Name: "app", Repo: "C:/code/app"}}, func(method string, params json.RawMessage) (any, error) {
		mu.Lock()
		got = append(got, method+" "+string(params))
		mu.Unlock()
		switch method {
		case "start_session":
			return map[string]string{"run_id": "r-1"}, nil
		case "runs":
			return []string{"r-1"}, nil
		}
		return nil, errors.New("unknown method " + method)
	})
	waitFor(t, "the queued session to start", func() bool { return h.Queue()[0].Status == Done })
	q := h.Queue()[0]
	if string(q.Result) != `{"run_id":"r-1"}` || q.Origin["discord_channel"] != "42" || q.DoneAt == nil {
		t.Fatalf("item: %+v", q)
	}
	mu.Lock()
	if len(got) != 1 || got[0] != `start_session {"message":"update deps","repo":"C:/code/app"}` {
		t.Fatalf("calls: %q", got)
	}
	mu.Unlock()

	// Online: calls go straight through, and so does new queued work.
	if !h.Online("pc") {
		t.Fatal("not online")
	}
	var runs []string
	if err := h.Call("pc", "runs", map[string]any{}, &runs); err != nil || len(runs) != 1 {
		t.Fatalf("runs %v %v", runs, err)
	}
	if err := h.Call("pc", "nope", nil, nil); err == nil || err.Error() != "unknown method nope" {
		t.Fatalf("an error answer: %v", err)
	}
	it2, _ := h.Enqueue("pc", "nope", nil, "bad", nil)
	waitFor(t, "the failing item", func() bool {
		for _, q := range h.Queue() {
			if q.ID == it2.ID {
				return q.Status == Failed
			}
		}
		return false
	})

	// Projects change: the machine says so.
	hellos <- Hello{Machine: "pc", Version: "test", Projects: []Project{{Name: "app", Repo: "C:/code/app"}, {Name: "site", Repo: "C:/code/site"}}}
	waitFor(t, "the new project", func() bool { return len(h.Machines()[0].Projects) == 2 })

	stop()
	waitFor(t, "the machine to go offline", func() bool { return !h.Online("pc") })
	m := h.Machines()[0]
	if m.Online || m.Name != "pc" || m.LastSeen.IsZero() {
		t.Fatalf("machine: %+v", m)
	}

	// Cancelled work does not run.
	it3, _ := h.Enqueue("pc", "runs", nil, "later", nil)
	if err := h.Cancel(it3.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.Cancel(it3.ID); err == nil {
		t.Fatal("cancelled twice")
	}
	stop, _ = machine(t, h, "pc", nil, func(method string, _ json.RawMessage) (any, error) {
		t.Errorf("ran %s", method)
		return nil, nil
	})
	waitFor(t, "the second link", func() bool { return h.Online("pc") })
	time.Sleep(50 * time.Millisecond)
	stop()
	waitFor(t, "the link to end", func() bool { return !h.Online("pc") })
}

func TestALinkMustSayHello(t *testing.T) {
	h, _ := Open(t.TempDir())
	hubEnd, pcEnd := net.Pipe()
	go h.Attach(hubEnd)
	go func() { _, _ = pcEnd.Write([]byte(`{"id":1,"method":"runs"}` + "\n")) }()
	buf := make([]byte, 200)
	n, _ := pcEnd.Read(buf)
	if string(buf[:n]) == "" || h.Online("") {
		t.Fatalf("answer %q", buf[:n])
	}
}

// crew commands on the server reach the running hub through its socket.
func TestControlThroughTheSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "hub") // short: socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	h, _ := Open(dir)
	l, err := Listen(dir)
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	defer l.Close()
	go func() { _ = h.Serve(l) }()
	if _, err := Listen(dir); err == nil {
		t.Fatal("a second server started")
	}
	if err := Ask(dir, "enqueue", EnqueueParams{Machine: "pc", Method: "runs"}, nil); err == nil {
		t.Fatal("queued for a machine that never linked")
	}
	conn, err := net.Dial("unix", SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Answer(conn, conn, Hello{Machine: "pc"}, nil, func(m string, _ json.RawMessage) (any, error) { return "ran " + m, nil })
	}()
	waitFor(t, "the link", func() bool { return h.Online("pc") })
	var ms []Machine
	if err := Ask(dir, "machines", nil, &ms); err != nil || len(ms) != 1 || !ms[0].Online {
		t.Fatalf("machines %+v %v", ms, err)
	}
	var res string
	if err := Ask(dir, "call", map[string]any{"machine": "pc", "method": "version"}, &res); err != nil || res != "ran version" {
		t.Fatalf("call %q %v", res, err)
	}
	var it Item
	if err := Ask(dir, "enqueue", EnqueueParams{Machine: "pc", Method: "runs", Label: "list"}, &it); err != nil || it.ID == "" {
		t.Fatalf("enqueue %+v %v", it, err)
	}
	waitFor(t, "the item to run", func() bool {
		var q []Item
		_ = Ask(dir, "queue", nil, &q)
		return len(q) == 1 && q[0].Status == Done
	})
	conn.Close()
	<-done
	waitFor(t, "the link to end", func() bool { return !h.Online("pc") })
}
