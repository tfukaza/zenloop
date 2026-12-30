package sdk

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
)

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
func (a *Session) SetWorkLimits(l WorkLimits) error {
	s := a.session
	v, err := l.resolve()
	if err != nil {
		return &ConfigError{err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closedLocked() {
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
	if err := a.lifecycleError(agentFirst); err != nil {
		return nil, err
	}
	d := a.configuration()
	prepared, err := d.tools.PrepareBackground(name, args)
	if err != nil {
		return nil, err
	}
	id, err := a.session.NewID(a.ctx, name)
	if err != nil {
		return nil, a.admissionError(err, agentFirst)
	}
	call := model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: args})
	return a.startTool(d, call, prepared)
}

func (a *Session) startTool(d *preparedDefinition, call model.ToolCall, p tool.PreparedCall) (*ToolRun, error) {
	s := a.session
	s.mu.Lock()
	if err := a.lifecycleError(agentFirst); err != nil {
		s.mu.Unlock()
		return nil, err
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
		text, err, canceled := a.executeTool(ctx, d, origin, r.ID(), call, p)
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
		if !a.teardown.Deleting() {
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

type completion struct {
	id     string
	kind   work.Kind
	name   string
	status work.Status
	text   string
	data   tool.Result
	err    error
}

func (c completion) message() string {
	var b strings.Builder
	b.WriteString("<background-result id=\"")
	_ = xml.EscapeText(&b, []byte(c.id))
	b.WriteString("\" kind=\"")
	_ = xml.EscapeText(&b, []byte(c.kind))
	b.WriteString("\" name=\"")
	_ = xml.EscapeText(&b, []byte(c.name))
	b.WriteString("\"><status>")
	b.WriteString(string(c.status))
	b.WriteString("</status><output>")
	if c.kind == work.ToolKind {
		result := model.ToolResultInput{CallID: c.id, Name: c.name, Data: c.data.Data, Content: c.data.Content}
		if c.err != nil {
			result.Error = &model.ToolError{Message: c.err.Error()}
		}
		_ = xml.EscapeText(&b, []byte(model.NewToolResult(result).Envelope()))
	} else {
		_ = xml.EscapeText(&b, []byte(c.text))
	}
	b.WriteString("</output>")
	if c.err != nil {
		b.WriteString("<error>")
		_ = xml.EscapeText(&b, []byte(c.err.Error()))
		b.WriteString("</error>")
	}
	b.WriteString("</background-result>")
	return b.String()
}

func (a *Session) drainCompletions(ctx context.Context) (bool, error) {
	applied := false
	for {
		a.mu.Lock()
		if len(a.completions) == 0 {
			a.mu.Unlock()
			return applied, nil
		}
		c := a.completions[0]
		a.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return applied, err
		}
		input := model.MessageInput{Role: model.User, Text: c.message()}
		if c.kind == work.ToolKind {
			result := model.ToolResultInput{CallID: c.id, Name: c.name, Data: c.data.Data, Content: c.data.Content}
			if c.err != nil {
				result.Error = &model.ToolError{Message: c.err.Error()}
			}
			input.BackgroundResults = []model.ToolResult{model.NewToolResult(result)}
			for _, part := range result.Content {
				if !part.Image.Empty() {
					if input.Content == nil {
						input.Content = []model.ContentPart{{Text: input.Text}}
					}
					input.Content = append(input.Content, part)
				}
			}
		}
		if err := a.appendMessage(model.NewMessage(input)); err != nil {
			return applied, err
		}
		a.mu.Lock()
		a.completions[0] = completion{}
		a.completions = a.completions[1:]
		if len(a.completions) == 0 {
			a.completions = nil
		}
		a.mu.Unlock()
		applied = true
	}
}

func (a *Session) backgroundNotice() string {
	var b strings.Builder
	for _, i := range a.runningBackground() {
		if b.Len() == 0 {
			b.WriteString("<background-work>\n")
		}
		fmt.Fprintf(&b, "<%s id=\"", i.Kind)
		_ = xml.EscapeText(&b, []byte(i.ID))
		b.WriteString("\" name=\"")
		_ = xml.EscapeText(&b, []byte(i.Name))
		b.WriteString("\" status=\"running\" />\n")
	}
	if b.Len() == 0 {
		return ""
	}
	b.WriteString("</background-work>")
	return b.String()
}
