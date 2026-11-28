package api

// CredentialStatus describes availability without reading a credential value.
type CredentialStatus struct {
	Client    string `json:"client"`
	Provider  string `json:"provider"`
	Source    string `json:"source"`
	Route     string `json:"route,omitempty"`
	Auth      string `json:"auth,omitempty"`
	Reference string `json:"reference,omitempty"`
	State     string `json:"state"`
}

// ModelChoice identifies a model declared by the project.
type ModelChoice struct {
	Definition string `json:"definition"`
	Model      string `json:"model"`
	Client     string `json:"client,omitempty"`
	Provider   string `json:"provider,omitempty"`
}

// ProjectSettings describes the current project configuration.
type ProjectSettings struct {
	ToolPlacement          ToolPlacement      `json:"tool_placement"`
	Models                 []ModelChoice      `json:"models"`
	Credentials            []CredentialStatus `json:"credentials"`
	IdleHibernateAfter     string             `json:"idle_hibernate_after"`
	DisableIdleWakeup      bool               `json:"disable_idle_wakeup"`
	MaxPendingOperations   int                `json:"max_pending_operations,omitempty"`
	MaxPendingBytes        int                `json:"max_pending_bytes,omitempty"`
	OperationBatchSize     int                `json:"operation_batch_size,omitempty"`
	MaxBackgroundTools     int                `json:"max_background_tools,omitempty"`
	MaxActiveSubagentTasks int                `json:"max_active_subagent_tasks,omitempty"`
}

// AgentSettings describes the last committed settings of one agent.
type AgentSettings struct {
	ToolPlacement      ToolPlacement `json:"tool_placement"`
	SessionID          string        `json:"session_id"`
	AgentID            string        `json:"agent_id"`
	Model              string        `json:"model"`
	Client             string        `json:"client,omitempty"`
	Provider           string        `json:"provider,omitempty"`
	Images             bool          `json:"images"`
	MaxOutputTokens    int           `json:"max_output_tokens"`
	MaxModelCalls      int           `json:"max_model_calls"`
	MaxConcurrentTools int           `json:"max_concurrent_tools"`
	ModelTimeout       string        `json:"model_timeout"`
	ToolTimeout        string        `json:"tool_timeout"`
	Pinned             bool          `json:"pinned"`
}

// ToolPlacement describes effective tool execution for a project or saved agent.
type ToolPlacement struct {
	Mode           string `json:"mode"`
	ImageID        string `json:"image_id,omitempty"`
	OwnerSessionID string `json:"owner_session_id,omitempty"`
}
