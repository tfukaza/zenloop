package sdk

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"
	"github.com/tfukaza/zenloop/sdk/work"
)

type AgentStatus string

const (
	AgentUnassigned AgentStatus = lifecycle.StatusUnassigned
	AgentIdle       AgentStatus = lifecycle.StatusIdle
	AgentRunning    AgentStatus = lifecycle.StatusRunning
	AgentStopping   AgentStatus = lifecycle.StatusStopping
	AgentStopped    AgentStatus = lifecycle.StatusStopped
	AgentFailed     AgentStatus = lifecycle.StatusFailed
	AgentClosing    AgentStatus = lifecycle.StatusClosing
	AgentClosed     AgentStatus = lifecycle.StatusClosed
	AgentDeleting   AgentStatus = lifecycle.StatusDeleting
	AgentDeleted    AgentStatus = lifecycle.StatusDeleted
)

type AgentSnapshot struct {
	ID          string
	SessionID   string
	ParentID    string // Empty for the root.
	Name        string
	Description string
	Parameters  agentctx.AgentParameters
	Subagents   []agentctx.SubagentInfo
	Status      AgentStatus
	// Activities lists the kinds of work currently in progress, in sorted order.
	Activities []AgentActivity

	Hibernated     bool
	ResidencyError string
}

func (a *Session) Snapshot() AgentSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	taskStatus := a.runStatusLocked()
	snapshot := AgentSnapshot{
		ParentID: a.parentID, ID: a.id, SessionID: a.runtime.id, Name: a.definition.baseline.name, Description: a.definition.baseline.description,
		Parameters: a.definition.baseline.parameters.Clone(), Subagents: subagentInfos(a.definition.baseline),
		Status: AgentStatus(a.state.Status(taskStatus)), Activities: a.activitiesLocked(taskStatus), Hibernated: a.conversation.sleeping,
	}
	if a.conversation.residencyErr != nil {
		snapshot.ResidencyError = a.conversation.residencyErr.Error()
	}
	return snapshot
}

// Root returns the root of the host-owned agent tree.
func (a *Session) Root() *Session { return a.runtime.root }

// Agents returns snapshots of this session and its retained descendants.
func (a *Session) Agents() []AgentSnapshot {
	s := a.runtime
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AgentSnapshot
	for _, child := range s.agents {
		if a.containsLocked(child) {
			out = append(out, child.Snapshot())
		}
	}
	return out
}

// Agent looks up a retained session in this subtree.
func (a *Session) Agent(id string) (*Session, bool) {
	s := a.runtime
	s.mu.Lock()
	defer s.mu.Unlock()
	child := s.agentIndex[id]
	if child == nil || !a.containsLocked(child) {
		return nil, false
	}
	return child, true
}

// Work looks up a background tool run belonging to this subtree.
func (a *Session) Work(id string) (work.Handle, bool) {
	s := a.runtime
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.work {
		info := h.Snapshot()
		if info.ID == id && a.containsLocked(s.agentIndex[info.AgentID]) {
			return h, true
		}
	}
	return nil, false
}

func (a *Session) containsLocked(child *Session) bool {
	for child != nil {
		if child == a {
			return true
		}
		child = a.runtime.agentIndex[child.parentID]
	}
	return false
}

// Subscription coalesces committed state invalidations. Register before reading
// snapshots; notifications carry neither replay nor transactional guarantees.
type Subscription struct {
	Changed   <-chan struct{}
	changes   chan struct{}
	session   *sessionRuntime
	stop      func() bool
	stopOwner func() bool
	once      sync.Once
}

// Observe registers coalesced state invalidations until the caller or this session closes.
// Shared runtime changes may cause extra notifications; read this session's scoped snapshots.
func (a *Session) Observe(ctx context.Context) (*Subscription, error) {
	return a.runtime.subscribe(ctx, a)
}

func (s *sessionRuntime) subscribe(ctx context.Context, owner *Session) (*Subscription, error) {
	if ctx == nil {
		return nil, errNilContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := owner.lifecycleError(sessionFirst); err != nil {
		return nil, err
	}
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	changes := make(chan struct{}, 1)
	sub := &Subscription{Changed: changes, changes: changes, session: s}
	if s.observers == nil {
		s.observers = make(map[*Subscription]struct{})
	}
	s.observers[sub] = struct{}{}
	sub.stop = context.AfterFunc(ctx, sub.Close)
	sub.stopOwner = context.AfterFunc(owner.lifetime.Context, sub.Close)
	return sub, nil
}

// Close unregisters this subscription. It is safe to call more than once.
func (sub *Subscription) Close() {
	sub.once.Do(func() {
		s := sub.session
		s.observerMu.Lock()
		if _, ok := s.observers[sub]; ok {
			delete(s.observers, sub)
			close(sub.changes)
		}
		if sub.stopOwner != nil {
			sub.stopOwner()
		}
		if sub.stop != nil {
			sub.stop()
		}
		s.observerMu.Unlock()
	})
}

func (s *sessionRuntime) notifyObservers() {
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	for sub := range s.observers {
		select {
		case sub.changes <- struct{}{}:
		default:
		}
	}
}

func (s *sessionRuntime) closeObservers() {
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	for sub := range s.observers {
		select {
		case sub.changes <- struct{}{}:
		default:
		}
		close(sub.changes)
		if sub.stopOwner != nil {
			sub.stopOwner()
		}
		if sub.stop != nil {
			sub.stop()
		}
		delete(s.observers, sub)
	}
}

func (a *Session) failLocked() { a.state = a.state.FailedState() }

func (a *Session) hasAssignmentLocked() bool { return a.currentTask != nil }

// AgentActivity describes work in progress. An agent can have several
// activities at once, including multiple operations of the same kind.
type AgentActivity string

const (
	AgentActivityPreparingTask    AgentActivity = "preparing_task"
	AgentActivityRunningTask      AgentActivity = "running_task"
	AgentActivityProcessingQueue  AgentActivity = "processing_queue"
	AgentActivityReadingInbox     AgentActivity = "reading_inbox"
	AgentActivitySendingMessage   AgentActivity = "sending_message"
	AgentActivityListingChannels  AgentActivity = "listing_channels"
	AgentActivityManagingChannels AgentActivity = "managing_channels"
	AgentActivityPreparingChild   AgentActivity = "preparing_child"
	AgentActivityReadingContext   AgentActivity = "reading_context"
	AgentActivityEditingContext   AgentActivity = "editing_context"
	AgentActivityConfiguring      AgentActivity = "configuring"
	AgentActivityPreparingContext AgentActivity = "preparing_context"
	AgentActivityCallingModel     AgentActivity = "calling_model"
	AgentActivityCallingTools     AgentActivity = "calling_tools"
	AgentActivityReviewingResult  AgentActivity = "reviewing_result"
	AgentActivityFinishingTask    AgentActivity = "finishing_task"
)

func (a *Session) activitiesLocked(taskStatus work.Status) []AgentActivity {
	activities := slices.Sorted(maps.Keys(a.activities))
	if taskStatus == work.Running {
		index, _ := slices.BinarySearch(activities, AgentActivityRunningTask)
		activities = slices.Insert(activities, index, AgentActivityRunningTask)
	}
	return activities
}

func (a *Session) beginActivity(activity AgentActivity) func() {
	a.mu.Lock()
	a.startActivityLocked(activity)
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		a.finishActivityLocked(activity)
		a.mu.Unlock()
	}
}

func (a *Session) startActivityLocked(activity AgentActivity) {
	if a.activities == nil {
		a.activities = make(map[AgentActivity]int)
	}
	a.activities[activity]++
	if a.activities[activity] == 1 {
		a.runtime.notifyObservers()
	}
}

func (a *Session) finishActivityLocked(activity AgentActivity) {
	a.activities[activity]--
	if a.activities[activity] == 0 {
		delete(a.activities, activity)
		a.runtime.notifyObservers()
	}
}
