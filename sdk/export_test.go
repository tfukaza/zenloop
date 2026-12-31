package sdk

// TestRun exposes the executor to SDK tests that need to synchronize at its
// completion boundary independently of the session scheduler.
type TestRun = sessionTask

func (a *Session) StartRunForTest(input UserMessage) (*TestRun, error) {
	return a.admitInput(input)
}

func (a *Session) CurrentRunForTest() *TestRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.latestTaskLocked()
}

func runSlot(a *Session) []*TestRun {
	if run := a.CurrentRunForTest(); run != nil {
		return []*TestRun{run}
	}
	return nil
}

var RunSlotForTest = runSlot
