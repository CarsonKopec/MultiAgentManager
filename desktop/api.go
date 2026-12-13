package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// apiProc owns one `crew api` process, the JSON-lines protocol crew serves
// for editors (see cmd/crew/cmd_api.go). It starts the process on first use
// and again after it exits; requests in flight when it exits fail.
type apiProc struct {
	// command makes the `crew api` process when it is started: crew here,
	// or crew on a server over SSH.
	command func() (*exec.Cmd, error)
	// push receives lines crew sends on its own: a watched run's events.
	push func(line string)
	// exited is told when a running process ends.
	exited func(err error)
	// log receives crew's stderr.
	log func(line string)

	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	done    chan struct{} // closed when cmd has exited
	nextID  int64
	pending map[int64]chan apiReply
	tail    string // the end of stderr, for exit messages
	closed  bool
}

type apiReply struct {
	result json.RawMessage
	err    error
}

// errClosed is returned once the app is shutting down.
var errClosed = errors.New("crew is shutting down")

// start launches `crew api` unless it is running. Callers hold p.mu.
func (p *apiProc) start() error {
	if p.closed {
		return errClosed
	}
	if p.cmd != nil {
		return nil
	}
	cmd, err := p.command()
	if err != nil {
		return err
	}
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not start %s: %w", cmd.Path, err)
	}
	p.cmd, p.stdin, p.tail, p.done = cmd, stdin, "", make(chan struct{})
	if p.pending == nil {
		p.pending = map[int64]chan apiReply{}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		p.readStdout(stdout)
	}()
	go func() {
		defer wg.Done()
		p.readStderr(stderr)
	}()
	go func() {
		wg.Wait()
		werr := cmd.Wait()
		p.ended(cmd, werr)
	}()
	return nil
}

func (p *apiProc) readStdout(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		p.route(sc.Bytes())
	}
}

func (p *apiProc) readStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 16<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		p.mu.Lock()
		t := p.tail + line + "\n"
		if len(t) > 2000 {
			t = t[len(t)-2000:]
		}
		p.tail = t
		p.mu.Unlock()
		if p.log != nil && strings.TrimSpace(line) != "" {
			p.log("crew api: " + line)
		}
	}
}

// route answers a pending request or passes a pushed line on.
func (p *apiProc) route(line []byte) {
	if len(strings.TrimSpace(string(line))) == 0 {
		return
	}
	var msg struct {
		ID     *int64          `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
		Run    string          `json:"run"`
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		if p.log != nil {
			p.log(fmt.Sprintf("crew api: unreadable line: %.200s", line))
		}
		return
	}
	if msg.Run != "" {
		if p.push != nil {
			p.push(string(line))
		}
		return
	}
	if msg.ID == nil {
		if msg.Error != "" && p.log != nil {
			p.log("crew api: " + msg.Error)
		}
		return
	}
	p.mu.Lock()
	ch := p.pending[*msg.ID]
	delete(p.pending, *msg.ID)
	p.mu.Unlock()
	if ch == nil {
		return
	}
	if msg.Error != "" {
		ch <- apiReply{err: errors.New(msg.Error)}
		return
	}
	res := msg.Result
	if len(res) == 0 {
		res = json.RawMessage("null")
	}
	ch <- apiReply{result: res}
}

// ended fails the requests of a process that exited.
func (p *apiProc) ended(cmd *exec.Cmd, werr error) {
	p.mu.Lock()
	if p.cmd != cmd {
		p.mu.Unlock()
		return
	}
	why := "crew api exited"
	if werr != nil {
		why += " (" + werr.Error() + ")"
	}
	if t := strings.TrimSpace(p.tail); t != "" {
		why += ": " + t
	}
	err := errors.New(why)
	if p.closed {
		err = errClosed
	}
	pending := p.pending
	p.pending = map[int64]chan apiReply{}
	close(p.done)
	p.cmd, p.stdin, p.done = nil, nil, nil
	closed := p.closed
	p.mu.Unlock()
	for _, ch := range pending {
		ch <- apiReply{err: err}
	}
	if !closed && p.exited != nil {
		p.exited(err)
	}
}

// Call sends one request and waits for its answer. params is a JSON object
// (or empty); a timeout of zero waits as long as the process lives.
func (p *apiProc) Call(method string, params json.RawMessage, timeout time.Duration) (json.RawMessage, error) {
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	p.mu.Lock()
	if err := p.start(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	p.nextID++
	id := p.nextID
	ch := make(chan apiReply, 1)
	p.pending[id] = ch
	line, err := json.Marshal(struct {
		ID     int64           `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}{id, method, params})
	if err == nil {
		_, err = p.stdin.Write(append(line, '\n'))
	}
	if err != nil {
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, fmt.Errorf("crew api: %w", err)
	}
	p.mu.Unlock()
	var expire <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		expire = t.C
	}
	select {
	case r := <-ch:
		return r.result, r.err
	case <-expire:
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, fmt.Errorf("crew api: %s timed out after %s", method, timeout.Round(time.Second))
	}
}

// Running reports whether a crew api process is up.
func (p *apiProc) Running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cmd != nil
}

// Close ends the process: closing stdin stops `crew api` cleanly, and it is
// killed if it lingers. Runners keep running on their own.
func (p *apiProc) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.stop(true)
}

// restart stops a running process so the next call starts a fresh one,
// such as after the crew executable changed.
func (p *apiProc) restart() { p.stop(false) }

// stop closes the process's stdin and kills it if it has not exited within
// two seconds; wait says whether to wait for that.
func (p *apiProc) stop(wait bool) {
	p.mu.Lock()
	cmd, stdin, done := p.cmd, p.stdin, p.done
	p.mu.Unlock()
	if cmd == nil {
		return
	}
	_ = stdin.Close()
	kill := func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}
	}
	if wait {
		kill()
	} else {
		go kill()
	}
}
