package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// ErrWorkCapacity means an active-work admission limit has been reached.
var ErrWorkCapacity = errors.New("background work capacity exceeded")

// WorkLimits bounds simultaneous background tools and subagent tasks. Zero
// fields select four tools and sixteen subagent tasks. Completed work is retained.
type WorkLimits struct {
	MaxBackgroundTools int
	MaxSubagentTasks   int
}

func (l WorkLimits) resolve() (WorkLimits, error) {
	if l.MaxBackgroundTools == 0 {
		l.MaxBackgroundTools = 4
	}
	if l.MaxSubagentTasks == 0 {
		l.MaxSubagentTasks = 16
	}
	if l.MaxBackgroundTools < 1 || l.MaxSubagentTasks < 1 {
		return l, fmt.Errorf("work limits must be positive")
	}
	return l, nil
}

// ToolRun retains a background tool's outcome. Wait deadlines affect waiting only.
type ToolRun struct {
	mu     sync.Mutex
	info   work.Info
	done   chan struct{}
	cancel context.CancelFunc
	data   tool.Result
	err    error
}

func (r *ToolRun) ID() string { return r.info.ID }

func (r *ToolRun) Done() <-chan struct{} { return r.done }

func (r *ToolRun) Cancel() { r.cancel() }

func (r *ToolRun) Snapshot() work.Info { r.mu.Lock(); defer r.mu.Unlock(); return r.info }

func (r *ToolRun) Status() work.Status { return r.Snapshot().Status }

func (r *ToolRun) Wait(ctx context.Context) (tool.Result, error) {
	if ctx == nil {
		return tool.Result{}, errNilContext
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return tool.Result{}, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.data.Clone(), r.err
}

// Background returns owned snapshots of work directly invoked by this agent.
func (a *Session) Background() []work.Info { return scopedWork{a}.List() }

// Background returns owned snapshots of every retained background invocation.
func (s *sessionRuntime) Background() []work.Info {
	s.mu.Lock()
	handles := append([]work.Handle(nil), s.work...)
	s.mu.Unlock()
	out := make([]work.Info, 0, len(handles))
	for _, h := range handles {
		out = append(out, h.Snapshot())
	}
	return out
}

// runningBackground avoids snapshotting retained completed work for reminders.
func (a *Session) runningBackground() []work.Info {
	a.session.mu.Lock()
	var handles []work.Handle
	for _, h := range a.invoked {
		select {
		case <-h.Done():
			continue
		default:
		}
		handles = append(handles, h)
	}
	a.session.mu.Unlock()
	var infos []work.Info
	for _, h := range handles {
		if info := h.Snapshot(); info.Status == work.Running {
			infos = append(infos, info)
		}
	}
	return infos
}

type scopedWork struct{ a *Session }

func (c scopedWork) List() []work.Info {
	s := c.a.session
	s.mu.Lock()
	handles := append([]work.Handle(nil), c.a.invoked...)
	s.mu.Unlock()
	out := make([]work.Info, 0, len(handles))
	for _, h := range handles {
		out = append(out, h.Snapshot())
	}
	return out
}

func (c scopedWork) Lookup(id string) (work.Handle, bool) {
	s := c.a.session
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range c.a.invoked {
		if h.ID() == id {
			return h, true
		}
	}
	return nil, false
}

// SetWorkLimits changes admission limits without preempting admitted work.
func (s *sessionRuntime) SetWorkLimits(l WorkLimits) error {
	v, err := l.resolve()
	if err != nil {
		return &ConfigError{err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrSessionClosed
	}
	s.workLimits = v
	s.signal()
	return nil
}

// StartTool admits a registered background-capable tool with business arguments.
// It does not append a model tool call; completion is delivered to this agent.
func (a *Session) StartTool(name string, args json.RawMessage) (run *ToolRun, err error) {
	defer func() {
		if err != nil {
			a.emitWorkEvent(a.ctx, "", diagnosticEvent{Kind: tracing.EventToolRejected, Stage: "host", ToolName: name, Err: err})
		}
	}()
	if err := a.checkDeleted(); err != nil {
		return nil, err
	}
	d := a.configuration()
	t, ok := d.tools.Lookup(name)
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	options := tool.Execution(t)
	if options.Mode == tool.ForegroundOnly {
		return nil, fmt.Errorf("tool %q is foreground-only", name)
	}
	if options.Mode == tool.ModelChoice {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(args, &fields); err != nil {
			return nil, err
		}
		if fields == nil {
			return nil, fmt.Errorf("arguments must be object")
		}
		fields["background"] = json.RawMessage("true")
		var err error
		args, err = json.Marshal(fields)
		if err != nil {
			return nil, err
		}
	}
	id, err := a.session.NewID(a.ctx, name)
	if err != nil {
		return nil, err
	}
	call := model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: args})
	prepared, err := d.tools.PrepareCall(call)
	if err != nil {
		return nil, err
	}
	return a.startTool(d, call, prepared)
}

func (a *Session) startTool(d *preparedDefinition, call model.ToolCall, p tool.PreparedCall) (*ToolRun, error) {
	s := a.session
	s.mu.Lock()
	if err := a.checkDeleted(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if s.closed || s.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, ErrSessionClosed
	}
	if s.runningTools >= s.workLimits.MaxBackgroundTools {
		s.mu.Unlock()
		return nil, ErrWorkCapacity
	}
	a.mu.Lock()
	task := a.active
	a.mu.Unlock()
	owner := a.ctx
	origin := ""
	if task != nil {
		origin = task.id
	}
	if p.Options.Lifetime == work.TaskLifetime {
		if task == nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("task-lifetime tool requires an active task")
		}
		owner = task.ctx
	}
	timeout := p.Options.Timeout
	if timeout == 0 {
		timeout = d.parameters.ToolTimeout
	}
	ctx, cancel := context.WithTimeout(owner, timeout)
	r := &ToolRun{info: work.Info{ID: call.ID(), Kind: work.ToolKind, Name: call.Name(), AgentID: a.id, InvokedByAgentID: a.id, OriginTaskID: origin, Status: work.Running}, done: make(chan struct{}), cancel: cancel}
	if s.checkpoint != nil {
		record := &WorkCheckpoint{Info: r.info}
		if err := s.commitCheckpoint(Checkpoint{Work: record}); err != nil {
			cancel()
			s.mu.Unlock()
			return nil, err
		}
	}
	s.runningTools++
	s.work = append(s.work, r)
	a.invoked = append(a.invoked, r)
	s.workers.Add(1)
	a.workers.Add(1)
	s.mu.Unlock()
	s.signal()
	args := append(json.RawMessage(nil), p.Arguments...)
	go func() {
		defer s.workers.Done()
		defer a.workers.Done()
		if task != nil {
			<-task.traceReady
			task.mu.Lock()
			identity := task.traceIdentity
			task.mu.Unlock()
			ctx = tracing.WithContext(ctx, identity)
		}
		started := time.Now()
		a.emitWorkEvent(ctx, origin, diagnosticEvent{Kind: tracing.EventWorkStart, WorkID: r.ID(), ToolName: call.Name(), CallID: call.ID()})
		text, err, canceled := a.executeTool(ctx, d, origin, r.ID(), call, p.Tool, args)
		a.emitWorkEvent(ctx, origin, diagnosticEvent{Kind: tracing.EventWorkEnd, WorkID: r.ID(), ToolName: call.Name(), CallID: call.ID(), Duration: time.Since(started), Err: err})
		cancel()
		status := work.Completed
		if err != nil {
			status = work.Failed
			if canceled {
				status = work.Canceled
			}
		}
		if s.checkpoint != nil {
			record := &WorkCheckpoint{Info: r.info, Result: text.Clone()}
			record.Info.Status = status
			if err != nil {
				record.Error = err.Error()
			}
			if checkpointErr := s.commitCheckpoint(Checkpoint{Work: record}); checkpointErr != nil {
				err = errors.Join(err, checkpointErr)
				status = work.Failed
			}
		}
		r.mu.Lock()
		r.data = text
		r.err = err
		r.info.Status = status
		r.mu.Unlock()
		s.mu.Lock()
		a.mu.Lock()
		if !a.deleting {
			a.completions = append(a.completions, completion{id: r.ID(), kind: work.ToolKind, name: call.Name(), status: status, data: text, err: err})
		}
		a.mu.Unlock()
		s.runningTools--
		close(r.done)
		s.mu.Unlock()
		s.signal()
	}()
	return r, nil
}

func executeTool(ctx context.Context, t tool.Tool, c tool.Context, args json.RawMessage) (text tool.Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("tool panic")
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	return t.Execute(c, args)
}
