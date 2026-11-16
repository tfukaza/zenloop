package sdk

import (
	"fmt"
	"slices"
)

func (c AgentCallbacks) clone() AgentCallbacks {
	c.BeforeModel = slices.Clone(c.BeforeModel)
	c.AfterModel = slices.Clone(c.AfterModel)
	c.BeforeTask = slices.Clone(c.BeforeTask)
	c.AfterTask = slices.Clone(c.AfterTask)
	c.BeforeTool = slices.Clone(c.BeforeTool)
	c.AfterTool = slices.Clone(c.AfterTool)
	c.BeforeDelivery = slices.Clone(c.BeforeDelivery)
	c.AfterDelivery = slices.Clone(c.AfterDelivery)
	c.OnEvent = slices.Clone(c.OnEvent)
	return c
}

func (c AgentCallbacks) validate() error {
	for i, hook := range c.BeforeModel {
		if hook == nil {
			return fmt.Errorf("BeforeModel hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterModel {
		if hook == nil {
			return fmt.Errorf("AfterModel hook %d is nil", i)
		}
	}
	for i, hook := range c.BeforeTask {
		if hook == nil {
			return fmt.Errorf("BeforeTask hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterTask {
		if hook == nil {
			return fmt.Errorf("AfterTask hook %d is nil", i)
		}
	}
	for i, hook := range c.BeforeTool {
		if hook == nil {
			return fmt.Errorf("BeforeTool hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterTool {
		if hook == nil {
			return fmt.Errorf("AfterTool hook %d is nil", i)
		}
	}
	for i, hook := range c.BeforeDelivery {
		if hook == nil {
			return fmt.Errorf("BeforeDelivery hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterDelivery {
		if hook == nil {
			return fmt.Errorf("AfterDelivery hook %d is nil", i)
		}
	}
	for i, hook := range c.OnEvent {
		if hook == nil {
			return fmt.Errorf("OnEvent hook %d is nil", i)
		}
	}
	return nil
}

func copyHookList[T any](p *[]T) *[]T {
	if p == nil {
		return nil
	}
	v := slices.Clone(*p)
	return &v
}
