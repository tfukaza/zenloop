package sdk

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
)

// SystemNoticeSpec describes live state to include with subsequent model requests.
// An empty TaskID makes the notice live for the agent's lifetime.
type SystemNoticeSpec struct {
	Key, TaskID, Text string
}

// SystemNotice owns one live registration. Set and Close may run concurrently.
type SystemNotice struct {
	agent *Session
	spec  SystemNoticeSpec // guarded by agent.mu
}

// RegisterSystemNotice registers a live snapshot scoped to this agent or its active task.
func (a *Session) RegisterSystemNotice(spec SystemNoticeSpec) (*SystemNotice, error) {
	if strings.TrimSpace(spec.Key) == "" {
		return nil, fmt.Errorf("system notice key is required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.lifecycleErrorLocked(sessionFirst); err != nil {
		return nil, err
	}
	if spec.TaskID != "" && (a.active == nil || a.active.id != spec.TaskID) {
		return nil, fmt.Errorf("system notice task %q is not active", spec.TaskID)
	}
	for _, n := range a.liveNotices {
		if n.spec.Key == spec.Key {
			return nil, fmt.Errorf("system notice key %q is already registered", spec.Key)
		}
	}
	n := &SystemNotice{agent: a, spec: spec}
	a.liveNotices = append(a.liveNotices, n)
	return n, nil
}

// Set replaces the current text. An empty string temporarily suppresses the notice.
func (n *SystemNotice) Set(text string) error {
	a := n.agent
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.lifecycleErrorLocked(sessionFirst); err != nil {
		return err
	}
	if !slices.Contains(a.liveNotices, n) {
		return fmt.Errorf("system notice is no longer registered")
	}
	n.spec.Text = text
	return nil
}

// Close withdraws this registration. It is safe to call more than once.
func (n *SystemNotice) Close() {
	a := n.agent
	a.mu.Lock()
	defer a.mu.Unlock()
	if i := slices.Index(a.liveNotices, n); i >= 0 {
		a.liveNotices = slices.Delete(a.liveNotices, i, i+1)
	}
}

func (a *Session) systemNotices(taskID string, computed []string) []model.Message {
	var messages []model.Message
	add := func(text string) {
		if text != "" {
			messages = append(messages, model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[System notice]\n" + text}))
		}
	}
	for _, text := range computed {
		add(text)
	}
	add(a.backgroundNotice())
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, n := range a.liveNotices {
		if n.spec.TaskID == "" || n.spec.TaskID == taskID {
			add(n.spec.Text)
		}
	}
	return messages
}
