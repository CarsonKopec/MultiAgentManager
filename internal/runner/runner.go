package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/events"
	"crew/internal/execm"
	"crew/internal/ids"
	"crew/internal/integrations"
	"crew/internal/model"
	"crew/internal/redact"
	"crew/internal/rpc"
	"crew/internal/store"

	// Register backend adapters.
	_ "crew/internal/adapter/antigravity"
	_ "crew/internal/adapter/claudecode"
	_ "crew/internal/adapter/coderabbit"
	_ "crew/internal/adapter/codex"
	_ "crew/internal/adapter/gemini"
	_ "crew/internal/adapter/managed"
	_ "crew/internal/adapter/mock"
)

// Runner owns one run while it is active.
type Runner struct {
	Home     string
	RunID    string
	RunDir   string
	St       *store.Store
	C        *coord.Coordinator
	Bus      *events.Bus
	Red      *redact.Redactor
	Cfg      *config.Team
	Instance string
	Exe      string
	Log      *log.Logger

	srv         *rpc.Server
	clientToken string

	mu      sync.Mutex
	active  map[string]*activeTurn // by turn id
	tokens  map[string]*activeTurn // agent bridge tokens
	wakeCh  chan struct{}
	stopped bool

	// Headless reports when no further progress is possible without input.
	OnIdle func(reason string)
}

type activeTurn struct {
	ts       *coord.TurnStart
	caller   coord.Caller
	cancel   context.CancelFunc
	token    string
	writer   bool
	pid      int
	started  time.Time
	backend  string
	textSeen map[string]bool
	done     chan struct{} // closed when the turn ends
	bridged  atomic.Bool   // the agent connected to the crew MCP bridge
}

// Options configure a runner.
type Options struct {
	Home   string
	RunID  string
	Exe    string
	LogOut io.Writer
}

// Open loads a run and prepares a runner without starting it.
func Open(opt Options) (*Runner, error) {
	st, err := OpenStore(opt.Home)
	if err != nil {
		return nil, err
	}
	run, err := st.FindRun(opt.RunID)
	if err != nil {
		st.Close()
		return nil, err
	}
	cfg, err := config.FromSnapshot(run.ConfigJSON)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("pinned configuration is unreadable: %w", err)
	}
	red := redact.New()
	for _, a := range cfg.Agents {
		if a.APIKeyEnv != "" {
			red.AddEnv(a.APIKeyEnv)
		}
	}
	if cfg.Publish.TokenEnv != "" {
		red.AddEnv(cfg.Publish.TokenEnv)
	}
	dir := RunDir(opt.Home, run.ID)
	exe := opt.Exe
	if exe == "" {
		exe, _ = os.Executable()
	}
	lw := opt.LogOut
	if lw == nil {
		lw = io.Discard
	}
	r := &Runner{Home: opt.Home, RunID: run.ID, RunDir: dir, St: st, Bus: events.New(), Red: red, Cfg: cfg,
		Instance: ids.New("rn"), Exe: exe, Log: log.New(lw, "", log.LstdFlags),
		active: map[string]*activeTurn{}, tokens: map[string]*activeTurn{}, wakeCh: make(chan struct{}, 1)}
	r.C = coord.New(st, run, cfg, r.Bus, red, dir, r.Instance)
	r.C.SetWake(r.wake)
	if len(cfg.MCPServers) > 0 {
		r.C.SetExternal(integrations.New(cfg.MCPServers, run.RepoPath, red, r.Log.Printf))
	}
	return r, nil
}

func (r *Runner) wake() {
	select {
	case r.wakeCh <- struct{}{}:
	default:
	}
}

// ErrLeaseHeld means another runner is active for the run.
var ErrLeaseHeld = errors.New("another runner is already coordinating this run")

// Run serves the run until it reaches a terminal state or ctx ends.
// SessionIdleStop is how long a session's runner waits for the human's next
// message before it stops (the message starts a new one).
var SessionIdleStop = 10 * time.Minute

func (r *Runner) Run(ctx context.Context) error {
	ok, err := r.St.AcquireRunner(r.RunID, os.Getpid(), r.Instance, 20*time.Second)
	if err != nil {
		return err
	}
	if !ok {
		return ErrLeaseHeld
	}
	defer r.St.ReleaseRunner(r.RunID, r.Instance)
	// The run's clock runs only while a runner serves it: it stops when
	// this runner does (or, if it dies, at its last heartbeat; see
	// AcquireRunner), and the first scheduling pass restarts it if there
	// is work.
	defer r.stopClock()
	defer r.C.Ext.Close() // stop external MCP servers
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	tok, err := ClientToken(r.RunDir)
	if err != nil {
		return err
	}
	r.clientToken = tok
	srv, err := rpc.Listen(r.RunDir, r)
	if err != nil {
		return fmt.Errorf("cannot open the runner socket: %w", err)
	}
	r.srv = srv
	srv.Endpoint.PID = os.Getpid()
	srv.Endpoint.Instance = r.Instance
	srv.Endpoint.Started = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(srv.Endpoint)
	if err := os.WriteFile(filepath.Join(r.RunDir, "runner.json"), b, 0o600); err != nil {
		return err
	}
	go srv.Serve(ctx)
	defer srv.Close()
	r.Log.Printf("runner %s serving %s on %s %s", r.Instance, r.RunID, srv.Endpoint.Network, srv.Endpoint.Address)

	// Heartbeat keeps the coordinator lease; losing it stops scheduling.
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if ok, err := r.St.HeartbeatRunner(r.RunID, r.Instance); err == nil && !ok {
					r.Log.Printf("lost the coordinator lease; stopping")
					cancel()
					return
				}
			}
		}
	}()

	run, err := r.C.Run()
	if err != nil {
		return err
	}
	notes, err := r.C.Reconcile(ctx)
	if err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}
	for _, n := range notes {
		r.Log.Printf("reconcile: %s", n)
	}
	if run.Status == model.RunCreated {
		if err := r.C.Resume("runner"); err != nil {
			return err
		}
	}
	if ap := r.C.PendingExternal(); ap != "" {
		go r.C.Publish(ctx, ap)
	} else if id := r.C.PendingCI(); id != "" {
		go r.C.WatchCI(ctx, id)
	}

	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	idleSince, sessionIdleSince := time.Time{}, time.Time{}
	waiting, waitingKnown := false, false
	for {
		select {
		case <-ctx.Done():
			r.shutdown()
			return ctx.Err()
		case <-r.wakeCh:
		case <-tick.C:
		}
		active := r.activeCount()
		if res := r.C.Tick(active); res.CancelActive {
			r.Log.Printf("limit: %s; cancelling active turns", res.Reason)
			r.cancelAll()
		}
		run, err := r.C.Run()
		if err != nil {
			r.Log.Printf("read run: %v", err)
			continue
		}
		switch run.Status {
		case model.RunCancelling:
			r.cancelAll()
			n := r.C.CancelOperations()
			if r.activeCount() == 0 && n == 0 && r.C.ActiveOperations() == 0 {
				uncertain := r.uncertainProcesses()
				if err := r.C.FinalizeCancel(uncertain); err != nil {
					r.Log.Printf("finalize cancel: %v", err)
				}
			}
			continue
		case model.RunCompleted, model.RunFailed, model.RunCancelled:
			if r.activeCount() == 0 && r.C.ActiveOperations() == 0 {
				// Give attached clients a moment to receive the final events.
				time.Sleep(1500 * time.Millisecond)
				if r.C.ActiveOperations() > 0 {
					continue // applying the work to the repository
				}
				r.shutdown()
				return nil
			}
			continue
		}
		started := r.schedule(ctx, run)
		idle := started == 0 && r.activeCount() == 0 && r.C.ActiveOperations() == 0 && !r.C.RetryPending()
		// While nothing works and nothing can start, the run waits on the
		// operator, CI or a limit; that time does not count toward its limit.
		// A session that only waits for the human's next message needs no
		// runner: it stops, and the next message starts one again.
		if idle && run.Status == model.RunRunning && r.C.SessionLead() != "" && r.C.SessionWaiting() && !r.C.WatchingCI() && !r.C.WaitDeferred() {
			if sessionIdleSince.IsZero() {
				sessionIdleSince = time.Now()
			} else if time.Since(sessionIdleSince) > SessionIdleStop {
				r.Log.Printf("session waiting for the human; stopping until the next message")
				r.shutdown()
				return nil
			}
		} else {
			sessionIdleSince = time.Time{}
		}
		if idle != waiting || !waitingKnown {
			if err := r.C.SetWaiting(idle); err != nil {
				r.Log.Printf("waiting clock: %v", err)
			} else {
				waiting, waitingKnown = idle, true
			}
		}
		// An agent waiting out a usage limit continues on its own, so a run
		// with nothing else to do is not stuck.
		if r.OnIdle != nil {
			if idle && !(run.Status == model.RunRunning && r.C.WaitDeferred()) {
				if idleSince.IsZero() {
					idleSince = time.Now()
				} else if time.Since(idleSince) > 3*time.Second {
					q, a := r.C.WaitingForHuman()
					reason := ""
					switch {
					case run.Status == model.RunPaused:
						reason = "paused"
					case run.Status == model.RunBlocked:
						reason = "blocked: " + run.StatusReason
					case q+a > 0:
						reason = fmt.Sprintf("waiting for human input (%d question(s), %d approval(s))", q, a)
					default:
						reason = "no schedulable work (tasks blocked)"
					}
					r.OnIdle(reason)
					idleSince = time.Time{}
				}
			} else {
				idleSince = time.Time{}
			}
		}
	}
}

// stopClock starts the waiting clock as the runner stops, so time without a
// runner does not count toward the run's time limit.
func (r *Runner) stopClock() {
	run, err := r.St.GetRun(r.RunID)
	if err != nil || run.Status.Terminal() {
		return
	}
	if err := r.C.SetWaiting(true); err != nil {
		r.Log.Printf("waiting clock: %v", err)
	}
}

func (r *Runner) activeCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.active)
}

func (r *Runner) cancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, at := range r.active {
		at.cancel()
	}
}

// uncertainProcesses lists backend processes that survived cancellation.
func (r *Runner) uncertainProcesses() []string {
	var out []string
	turns, _ := r.St.ListTurns(r.RunID, "")
	for _, t := range turns {
		if t.PID > 0 && t.EndedAt != nil && execm.Alive(t.PID) && time.Since(*t.EndedAt) < time.Hour {
			execm.KillTree(t.PID)
			if execm.Alive(t.PID) {
				out = append(out, fmt.Sprintf("process %d from turn %s is still running", t.PID, t.ID))
			}
		}
	}
	return out
}

func (r *Runner) shutdown() {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	r.stopped = true
	r.mu.Unlock()
	r.cancelAll()
	r.C.CancelOperations()
	deadline := time.Now().Add(20 * time.Second)
	// A merge into the operator's repository is not cancelled; it finishes.
	for (r.activeCount() > 0 || r.C.ActiveOperations() > 0) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	// runner.json is left behind on purpose: removing it would race with a
	// newer runner publishing its own, and Alive ignores a stale descriptor
	// (it checks the process and dials the endpoint with the run's token).
}

// schedule starts turns within concurrency and writer limits.
func (r *Runner) schedule(ctx context.Context, run *model.Run) int {
	if run.Status != model.RunRunning {
		return 0
	}
	r.mu.Lock()
	busyAgents, busyTasks := map[string]bool{}, map[string]bool{}
	writers := 0
	for _, at := range r.active {
		busyAgents[at.ts.Agent.ID] = true
		if at.ts.Turn.TaskID != "" {
			busyTasks[at.ts.Turn.TaskID] = true
		}
		if at.writer {
			writers++
		}
	}
	n := len(r.active)
	r.mu.Unlock()
	cands, err := r.C.NextTurns(busyAgents, busyTasks, r.C.RequiredChecksRunning)
	if err != nil {
		r.Log.Printf("schedule: %v", err)
		return 0
	}
	started := 0
	for _, cand := range cands {
		if n >= r.Cfg.Execution.MaxConcurrentTurns {
			break
		}
		if cand.Writer && writers >= r.Cfg.Execution.MaxWritersPerRun {
			continue
		}
		if err := r.startTurn(ctx, cand); err != nil {
			if !errors.Is(err, coord.ErrNotSchedulable) {
				r.Log.Printf("start turn: %v", err)
			}
			continue
		}
		n++
		started++
		if cand.Writer {
			writers++
		}
	}
	return started
}

// workdirFor picks the workspace and access for a turn: workers write in
// the run worktree (with several workers, in their part's own copy);
// supervisors read a snapshot (for a check, of the run branch with every
// part merged); reviewers read an isolated checkout of the
// exact candidate.
func (r *Runner) workdirFor(ctx context.Context, ts *coord.TurnStart) (string, bool, error) {
	a := ts.Agent
	task := ts.Task
	if ts.Purpose == "owner" && task != nil {
		switch task.Kind {
		case model.KindImplement:
			ws, err := r.C.PrepareTaskWS(ctx, task)
			if err != nil {
				return "", false, err
			}
			return ws.Worktree, true, nil
		case model.KindReview:
			p, err := r.C.WS.Checkout(ctx, "review-"+task.CandidateCommit[:12]+"-"+a.Name, task.CandidateCommit)
			return p, false, err
		}
	}
	switch a.Role {
	case config.RoleWorker:
		return r.C.WS.Worktree, false, nil
	case config.RoleReviewer:
		if task != nil && task.CandidateCommit != "" {
			p, err := r.C.WS.Checkout(ctx, "review-"+task.CandidateCommit[:12]+"-"+a.Name, task.CandidateCommit)
			return p, false, err
		}
	case config.RoleResearcher:
		// Research for a part sees that part's copy as last committed.
		if task != nil && task.Kind == model.KindImplement {
			if head, err := r.C.TaskWS(task).Head(ctx); err == nil {
				p, err := r.C.WS.Checkout(ctx, "research-"+a.Name, head)
				return p, false, err
			}
		}
	}
	head, err := r.C.WS.Head(ctx)
	if err != nil {
		return "", false, err
	}
	p, err := r.C.WS.Checkout(ctx, "snapshot", head)
	return p, false, err
}

// toolImages reports whether a backend's model sees the images external MCP
// tools return. Only CLI backends get them, through the crew MCP bridge;
// the managed loop and in-process backends carry text only.
func toolImages(ad adapter.Adapter) bool {
	c := ad.Capabilities()
	return c.ToolInterface == "mcp" && c.ToolImages
}

// turnMinutes is an agent's turn time limit.
func (r *Runner) turnMinutes(agentID string) config.Limit {
	if a := r.Cfg.Agents[r.C.AgentName(agentID)]; a != nil && a.MaxTurnMinutes != 0 {
		return a.MaxTurnMinutes
	}
	return r.Cfg.Limits.MaxTurnMinutes
}

func (r *Runner) startTurn(ctx context.Context, cand coord.Schedulable) error {
	minutes := r.turnMinutes(cand.AgentID)
	// A turn with no time limit keeps its task for as long as it runs.
	lease := minutes.Minutes() + 5*time.Minute
	if minutes.Unlimited() {
		lease = 7 * 24 * time.Hour
	}
	ts, err := r.C.BeginTurn(cand.AgentID, cand.TaskID, cand.Purpose, lease)
	if err != nil {
		return err
	}
	acfg := r.Cfg.Agents[ts.Agent.Name]
	if acfg == nil {
		return r.C.EndTurn(ts, coord.TurnOutcome{Err: fmt.Errorf("agent %s missing from the pinned configuration", ts.Agent.Name), FailureKind: coord.FailIncompatible})
	}
	ad, err := adapter.Get(acfg.Backend)
	if err != nil {
		return r.C.EndTurn(ts, coord.TurnOutcome{Err: err, FailureKind: coord.FailIncompatible})
	}
	workdir, writable, err := r.workdirFor(ctx, ts)
	if err != nil {
		return r.C.EndTurn(ts, coord.TurnOutcome{Err: fmt.Errorf("workspace: %w", err), FailureKind: coord.FailOther})
	}
	native := ad.Capabilities().ToolInterface == "mcp"
	caller := coord.Caller{Agent: ts.Agent, TurnID: ts.Turn.ID, TaskID: cand.TaskID, Workdir: workdir, Writable: writable, Native: native,
		Images: toolImages(ad)}
	var tctx context.Context
	var cancel context.CancelFunc
	if minutes.Unlimited() {
		tctx, cancel = context.WithCancel(context.Background())
	} else {
		tctx, cancel = context.WithTimeout(context.Background(), minutes.Minutes())
	}
	at := &activeTurn{ts: ts, caller: caller, cancel: cancel, token: ids.Token(), writer: writable, started: time.Now(),
		backend: acfg.Backend, textSeen: map[string]bool{}, done: make(chan struct{})}
	r.mu.Lock()
	r.active[ts.Turn.ID] = at
	r.tokens[at.token] = at
	r.mu.Unlock()

	req := adapter.TurnRequest{
		RunID: r.RunID, TurnID: ts.Turn.ID, AgentName: ts.Agent.Name, Role: ts.Agent.Role, Agent: *acfg,
		Workdir: workdir, Writable: writable, Purpose: ts.Purpose, Base: r.C.Base,
		SystemPrompt:  r.C.SystemPrompt(ts.Agent, native),
		Prompt:        r.Red.String(r.C.TurnPrompt(ctx, ts, workdir, writable)),
		NativeSession: ts.Agent.SessionID,
		Tools:         r.C.ToolsFor(ctx, ts.Agent, !native),
		MaxSteps:      int(r.Cfg.Limits.MaxStepsPerTurn),
		ScratchDir:    filepath.Join(r.RunDir, "tmp"),
		Host:          &host{r: r, at: at},
		Inference:     r.Cfg.Inference,
		DataPolicy:    r.Cfg.DataPolicy,
	}
	r.Log.Printf("turn %s: %s (%s) %s task=%s workdir=%s writable=%v", ts.Turn.ID, ts.Agent.Name, acfg.Backend, ts.Purpose, cand.TaskID, workdir, writable)
	go func() {
		defer cancel()
		res, err := r.runAdapter(tctx, ad, req)
		if err != nil && adapter.KindOf(err) == coord.FailSessionLost && req.NativeSession != "" && tctx.Err() == nil {
			// The backend no longer has the agent's conversation (its
			// working directory moved, or the conversation is gone):
			// continue this turn in a new one that starts with a recap.
			r.Log.Printf("turn %s: %s's conversation %s could not be resumed: %v", ts.Turn.ID, ts.Agent.Name, req.NativeSession, err)
			r.C.SessionLost(ts, req.NativeSession, err)
			lost := res
			req.NativeSession = ""
			req.Prompt = r.Red.String(r.C.Recap(ts.Agent)) + req.Prompt
			res, err = r.runAdapter(tctx, ad, req)
			res.CostUSD += lost.CostUSD
			res.CostKnown = res.CostKnown || lost.CostKnown
			res.InputTokens += lost.InputTokens
			res.OutputTokens += lost.OutputTokens
		}
		out := coord.TurnOutcome{CostUSD: res.CostUSD, CostKnown: res.CostKnown, InputTokens: res.InputTokens,
			OutputTokens: res.OutputTokens, NativeSession: res.NativeSession, FinalText: res.FinalText}
		if err != nil {
			out.Err = err
			out.FailureKind = adapter.KindOf(err)
			if errors.Is(tctx.Err(), context.DeadlineExceeded) {
				out.FailureKind = coord.FailTimeout
				out.Err = fmt.Errorf("turn exceeded max_turn_minutes (%d): %w", minutes, err)
			} else if errors.Is(tctx.Err(), context.Canceled) {
				out.FailureKind = coord.FailCancelled
			}
			if out.FailureKind == coord.FailQuota {
				out.ResetAt = adapter.ResetAt(err, time.Now())
				out.PaymentNeeded = adapter.NeedsPayment(err.Error())
			}
		}
		if res.FinalText != "" {
			r.emitTurnText(at, res.FinalText, true)
		}
		if err := r.C.EndTurn(ts, out); err != nil {
			r.Log.Printf("end turn %s: %v", ts.Turn.ID, err)
		}
		r.mu.Lock()
		delete(r.active, ts.Turn.ID)
		delete(r.tokens, at.token)
		r.mu.Unlock()
		close(at.done)
		r.Log.Printf("turn %s ended: err=%v", ts.Turn.ID, err)
		r.wake()
	}()
	return nil
}

func (r *Runner) runAdapter(ctx context.Context, ad adapter.Adapter, req adapter.TurnRequest) (res adapter.TurnResult, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = adapter.Fail("error", "adapter panic: %v", p)
		}
	}()
	return ad.RunTurn(ctx, req)
}

// emitTurnText records agent text once per turn (final text often repeats
// streamed text).
func (r *Runner) emitTurnText(at *activeTurn, text string, final bool) {
	text = r.Red.String(text)
	key := hashStr(text)
	r.mu.Lock()
	seen := at.textSeen[key]
	streamed := len(at.textSeen)
	at.textSeen[key] = true
	r.mu.Unlock()
	if seen || (final && streamed > 0) {
		// The final summary repeats text that was already recorded.
		return
	}
	r.C.LogEvent(model.EvTurnText, at.ts.Turn.TaskID, at.ts.Agent.ID, at.ts.Agent.Name, firstLine(text, 160),
		map[string]any{"text": text, "turn_id": at.ts.Turn.ID})
}
