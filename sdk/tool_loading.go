package sdk

func sameDeferredAssignment(previous, next *preparedDefinition, name string) bool {
	return previous != nil && previous.deferredNames[name] && next.deferredNames[name] && next.selected.Tools[name]
}

func sameDeferredTool(previous, next *preparedDefinition, name string) bool {
	return sameDeferredAssignment(previous, next, name) &&
		previous.deferredFingerprints[name] == next.deferredFingerprints[name]
}

func (a *Session) reconcileDeferredLocked(d *preparedDefinition) {
	for name := range a.loadedTools {
		if !sameDeferredTool(a.preparedDefinition, d, name) {
			delete(a.loadedTools, name)
		}
	}
}

func (a *Session) deferredExposure(d *preparedDefinition) map[string]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loadedToolsForLocked(d)
}

func (a *Session) loadedToolsForLocked(d *preparedDefinition) map[string]bool {
	loaded := make(map[string]bool, len(a.loadedTools))
	for name, value := range a.loadedTools {
		if sameDeferredTool(a.preparedDefinition, d, name) {
			loaded[name] = value
		}
	}
	return loaded
}

func (a *Session) canRetainDeferredLocked(d *preparedDefinition, name string) bool {
	return a.preparedDefinition.selected.Tools[name] && sameDeferredTool(a.preparedDefinition, d, name)
}

func (a *Session) commitDeferred(d *preparedDefinition) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loadedTools == nil {
		a.loadedTools = map[string]bool{}
	}
	for n := range a.pendingLoads {
		if a.canRetainDeferredLocked(d, n) {
			a.loadedTools[n] = true
		}
	}
	a.pendingLoads = nil
}
