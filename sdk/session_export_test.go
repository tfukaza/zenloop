package sdk

import "github.com/tfukaza/zenloop/sdk/messaging"

// StartTaskForTest exercises assignment execution independently of tree orchestration.
func StartTaskForTest(a *Session, instruction string) (*Task, error) {
	s := a.session
	id, err := s.NewID(a.ctx, "task")
	if err != nil {
		if deleted := a.checkDeleted(); deleted != nil {
			return nil, deleted
		}
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.startErrorLocked(instruction); err != nil {
		return nil, err
	}
	a.pending = append(a.pending, pendingOperation{operation: Operation{Message: &instruction, Urgency: messaging.Urgent}, handle: &OperationHandle{done: make(chan struct{})}, bytes: len(instruction)})
	a.pendingBytes += len(instruction)
	a.suppressResume = false
	return s.startTaskLocked(a, nil, "", id, nil)
}

// SpawnForTest exercises the immediate model-tool spawning path.
func SpawnForTest(a *Session, name, instruction string, options SpawnOptions) (*Session, *Task, error) {
	return a.spawn(a.configuration(), name, instruction, options)
}
