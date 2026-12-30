package sdk

import (
	"encoding/json"
	"errors"

	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// Checkpoint contains one recoverable state transition. A host persists all
// fields of the transition together before returning success.
type Checkpoint struct {
	SessionID     string               `json:"session_id"`
	Agent         *AgentCheckpoint     `json:"agent,omitempty"`
	CreatedAgents []AgentCheckpoint    `json:"created_agents,omitempty"`
	Context       *ContextCheckpoint   `json:"context,omitempty"`
	Operation     *OperationCheckpoint `json:"operation,omitempty"`
	Task          *TaskCheckpoint      `json:"task,omitempty"`
	Work          *WorkCheckpoint      `json:"work,omitempty"`
}

// AgentCheckpoint retains identity and lifecycle metadata. RestoreState also
// supplies its reconstructed conversation in Messages.
type AgentCheckpoint struct {
	ID                   string                 `json:"id"`
	Forked               bool                   `json:"forked,omitempty"`
	ForkRootBinding      bool                   `json:"fork_root_binding,omitempty"`
	ParentID             string                 `json:"parent_id,omitempty"`
	Name                 string                 `json:"name"`
	Description          string                 `json:"description,omitempty"`
	Model                string                 `json:"model"`
	Status               AgentStatus            `json:"status"`
	ActiveTaskID         string                 `json:"active_task_id,omitempty"`
	Started              bool                   `json:"started"`
	InitialInstruction   string                 `json:"initial_instruction,omitempty"`
	DefinitionDigest     string                 `json:"definition_digest,omitempty"`
	Binding              json.RawMessage        `json:"binding,omitempty"`
	LoadedTools          []LoadedToolCheckpoint `json:"loaded_tools,omitempty"`
	ToolExposureVersions map[string]uint64      `json:"tool_exposure_versions,omitempty"`
	ToolSessionBindings  map[string]string      `json:"tool_session_bindings,omitempty"`
	Messages             []CheckpointMessage    `json:"messages,omitempty"`
	RuntimeCatalog       []RuntimeCatalogFact   `json:"runtime_catalog,omitempty"`
	RuntimeRevision      uint64                 `json:"runtime_revision,omitempty"`
	RuntimeSeeded        bool                   `json:"runtime_seeded,omitempty"`
}

// LoadedToolCheckpoint binds explicit loading to the authorized tool definition.
type LoadedToolCheckpoint struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

// ContextCheckpoint appends complete context units or replaces the agent window.
type ContextCheckpoint struct {
	AgentID  string              `json:"agent_id"`
	Replace  bool                `json:"replace,omitempty"`
	Messages []CheckpointMessage `json:"messages"`
}

// OperationStatus is the durable disposition of an admitted user message. The
// SDK writes only the three values below; a host may record others for states
// the SDK does not own, such as input a previous process never applied.
type OperationStatus string

const (
	OperationPending  OperationStatus = "pending"
	OperationApplied  OperationStatus = "applied"
	OperationRejected OperationStatus = "rejected"
)

// OperationCheckpoint retains user input and its admission or application status.
type OperationCheckpoint struct {
	ID      OperationID       `json:"id"`
	AgentID string            `json:"agent_id"`
	TaskID  string            `json:"task_id,omitempty"`
	Status  OperationStatus   `json:"status"`
	Error   string            `json:"error,omitempty"`
	Input   UserMessage       `json:"input"`
	Urgency messaging.Urgency `json:"urgency"`
}

// TaskCheckpoint contains a retained assignment and its outcome.
type TaskCheckpoint struct {
	Info   work.Info  `json:"info"`
	Result TaskResult `json:"result,omitzero"`
	Error  string     `json:"error,omitempty"`
}

// WorkCheckpoint contains a retained background tool and its outcome.
type WorkCheckpoint struct {
	Info   work.Info   `json:"info"`
	Result tool.Result `json:"result,omitzero"`
	Error  string      `json:"error,omitempty"`
}

// RestoreState supplies the saved agent tree in parent-first order.
type RestoreState struct {
	Agents []AgentCheckpoint
	Tasks  []TaskCheckpoint
	Work   []WorkCheckpoint
}

// CheckpointMessage preserves the display value and its opaque provider replay.
type CheckpointMessage ContextMessage

type checkpointReplay struct {
	Provider string       `json:"provider"`
	Model    string       `json:"model"`
	Endpoint string       `json:"endpoint"`
	Blocks   []model.JSON `json:"blocks"`
}

type checkpointMessageJSON struct {
	ID            MessageID            `json:"id"`
	Kind          string               `json:"kind,omitempty"`
	Message       model.Message        `json:"message"`
	Replay        *checkpointReplay    `json:"replay,omitempty"`
	Runtime       RuntimeContextRecord `json:"runtime,omitzero"`
	ToolState     *toolreplay.State    `json:"tool_state,omitempty"`
	ToolExposures []ToolExposure       `json:"tool_exposures,omitempty"`
}

// MarshalJSON encodes the replay independently of the display message.
func (m CheckpointMessage) MarshalJSON() ([]byte, error) {
	out := checkpointMessageJSON{ID: m.ID, Kind: m.Kind, Message: m.Message, Runtime: m.Runtime, ToolState: m.toolState, ToolExposures: m.toolExposures}
	if replay := m.Message.Replay(); !replay.Empty() {
		blocks := make([]model.JSON, 0, replay.Blocks().Len())
		for _, block := range replay.Blocks().All() {
			blocks = append(blocks, block)
		}
		out.Replay = &checkpointReplay{replay.Provider(), replay.Model(), replay.Endpoint(), blocks}
	}
	return json.Marshal(out)
}

// UnmarshalJSON reattaches opaque provider replay to the immutable message.
func (m *CheckpointMessage) UnmarshalJSON(data []byte) error {
	var in checkpointMessageJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if r := in.Replay; r != nil {
		if r.Provider == "" {
			return errors.New("checkpoint replay provider is required")
		}
		in.Message = in.Message.WithReplay(model.NewReplay(r.Provider, r.Model, r.Endpoint, r.Blocks))
	}
	*m = CheckpointMessage{ID: in.ID, Kind: in.Kind, Message: in.Message, Runtime: in.Runtime, toolState: in.ToolState, toolExposures: in.ToolExposures}
	return nil
}
