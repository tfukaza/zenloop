package tools

import (
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// ConfigureDefinition supplies the explicit validation contract for Publish.
func (Publish) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"body": map[string]any{
				"type": "string",
			},
			"queue": map[string]any{
				"type": "string",
			},
			"urgency": map[string]any{
				"enum": []any{"urgent", "normal"},
				"type": "string",
			},
		},
		"required": []any{"queue", "body"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"message_id": map[string]any{
				"type": "string",
			},
			"queue": map[string]any{
				"type": "string",
			},
			"recipients": map[string]any{
				"minimum": json.Number("0"),
				"type":    "integer",
			},
		},
		"required": []any{"message_id", "queue", "recipients"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for Subscribe.
func (Subscribe) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"echo": map[string]any{
				"type": "boolean",
			},
			"name": map[string]any{
				"type": "string",
			},
			"urgency": map[string]any{
				"enum": []any{"urgent", "normal"},
				"type": "string",
			},
		},
		"required": []any{"name"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"queue": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"queue"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for Unsubscribe.
func (Unsubscribe) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"queue": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"queue"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"ok": map[string]any{
				"type": "boolean",
			},
		},
		"required": []any{"ok"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for ListQueues.
func (ListQueues) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties":           map[string]any{},
		"type":                 "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"queues": map[string]any{
				"items": map[string]any{
					"additionalProperties": false,
					"properties": map[string]any{
						"closing": map[string]any{
							"type": "boolean",
						},
						"echo": map[string]any{
							"type": "boolean",
						},
						"id": map[string]any{
							"type": "string",
						},
						"name": map[string]any{
							"type": "string",
						},
						"owner_id": map[string]any{
							"type": "string",
						},
						"subscribers": map[string]any{
							"minimum": json.Number("0"),
							"type":    "integer",
						},
						"urgency": map[string]any{
							"enum": []any{"urgent", "normal"},
							"type": "string",
						},
					},
					"required": []any{"id", "name", "owner_id", "urgency", "echo", "subscribers", "closing"},
					"type":     "object",
				},
				"type": "array",
			},
		},
		"required": []any{"queues"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for PeekMessages.
func (PeekMessages) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"max_bytes": map[string]any{
				"minimum": json.Number("1"),
				"type":    "integer",
			},
			"max_messages": map[string]any{
				"minimum": json.Number("1"),
				"type":    "integer",
			},
			"urgent_only": map[string]any{
				"type": "boolean",
			},
		},
		"required": []any{"max_messages", "max_bytes"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"messages": map[string]any{
				"items": map[string]any{
					"additionalProperties": false,
					"properties": map[string]any{
						"body": map[string]any{
							"type": "string",
						},
						"from": map[string]any{
							"type": "string",
						},
						"id": map[string]any{
							"type": "string",
						},
						"queue": map[string]any{
							"type": "string",
						},
						"urgency": map[string]any{
							"enum": []any{"urgent", "normal"},
							"type": "string",
						},
					},
					"required": []any{"id", "from", "queue", "body", "urgency"},
					"type":     "object",
				},
				"type": "array",
			},
		},
		"required": []any{"messages"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for DeleteQueue.
func (DeleteQueue) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"discard": map[string]any{
				"type": "boolean",
			},
			"queue": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"queue"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"ok": map[string]any{
				"type": "boolean",
			},
		},
		"required": []any{"ok"},
		"type":     "object",
	}
}
