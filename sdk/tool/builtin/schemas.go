package builtin

import (
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// ConfigureDefinition supplies the explicit validation contract for Search.
func (Search) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"cursor": map[string]any{
				"description": "Opaque next_cursor from the previous page; keep other query arguments unchanged",
				"type":        "string",
			},
			"glob": map[string]any{
				"description": "Relative file glob such as **/*.go",
				"type":        "string",
			},
			"ignore_case": map[string]any{
				"type": "boolean",
			},
			"limit": map[string]any{
				"minimum": json.Number("1"),
				"type":    "integer",
			},
			"literal": map[string]any{
				"type": "boolean",
			},
			"mode": map[string]any{
				"enum": []any{"content", "files", "count"},
				"type": "string",
			},
			"path": map[string]any{
				"description": "Host path; relative to session working directory, default .",
				"type":        "string",
			},
			"pattern": map[string]any{
				"description": "Nonempty Go regex or literal text",
				"type":        "string",
			},
		},
		"required": []any{"pattern"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"counts": map[string]any{
				"items": map[string]any{
					"additionalProperties": false,
					"properties": map[string]any{
						"count": map[string]any{
							"maximum": json.Number("9223372036854775807"),
							"minimum": json.Number("-9223372036854775808"),
							"type":    "integer",
						},
						"path": map[string]any{
							"type": "string",
						},
					},
					"required": []any{"path", "count"},
					"type":     "object",
				},
				"type": []any{"array", "null"},
			},
			"matches": map[string]any{
				"items": map[string]any{
					"additionalProperties": false,
					"properties": map[string]any{
						"line": map[string]any{
							"maximum": json.Number("9223372036854775807"),
							"minimum": json.Number("-9223372036854775808"),
							"type":    "integer",
						},
						"path": map[string]any{
							"type": "string",
						},
						"text": map[string]any{
							"type": "string",
						},
					},
					"required": []any{"path", "line", "text"},
					"type":     "object",
				},
				"type": []any{"array", "null"},
			},
			"mode": map[string]any{
				"type": "string",
			},
			"next_cursor": map[string]any{
				"anyOf": []any{map[string]any{
					"type": "string",
				}, map[string]any{
					"type": "null",
				}},
			},
			"paths": map[string]any{
				"items": map[string]any{
					"type": "string",
				},
				"type": []any{"array", "null"},
			},
			"skipped_binary": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
			"skipped_large": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
			"truncated": map[string]any{
				"type": "boolean",
			},
		},
		"required": []any{"mode", "truncated", "skipped_binary", "skipped_large", "next_cursor"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for WriteFile.
func (WriteFile) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"content": map[string]any{
				"description": "Complete file content",
				"type":        "string",
			},
			"path": map[string]any{
				"description": "Absolute or session-relative file path",
				"type":        "string",
			},
		},
		"required": []any{"path", "content"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"bytes_written": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
		},
		"required": []any{"bytes_written"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for EditFile.
func (EditFile) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"new_string": map[string]any{
				"description": "Replacement text; may be empty",
				"type":        "string",
			},
			"old_string": map[string]any{
				"description": "Text to find; supply with new_string instead of patch",
				"type":        "string",
			},
			"patch": map[string]any{
				"description": "Single-file apply_patch-style update, instead of old_string/new_string",
				"type":        "string",
			},
			"path": map[string]any{
				"description": "Existing session-relative or absolute file path",
				"type":        "string",
			},
			"replace_all": map[string]any{
				"description": "Replace every matching occurrence; search/replace only; default false",
				"type":        "boolean",
			},
		},
		"required": []any{"path"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"bytes_written": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
			"edits_applied": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
			"path": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"path", "edits_applied", "bytes_written"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for WaitTool.
func (WaitTool) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"tool_run_id": map[string]any{
				"description": "Background tool run ID",
				"type":        "string",
			},
		},
		"required": []any{"tool_run_id"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"agent_id": map[string]any{
				"type": "string",
			},
			"id": map[string]any{
				"type": "string",
			},
			"invoked_by_agent_id": map[string]any{
				"type": "string",
			},
			"kind": map[string]any{
				"type": "string",
			},
			"name": map[string]any{
				"type": "string",
			},
			"origin_task_id": map[string]any{
				"type": "string",
			},
			"status": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"id", "kind", "name", "agent_id", "invoked_by_agent_id", "status"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for WaitAgent.
func (WaitAgent) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"task_id": map[string]any{
				"description": "Spawned agent task ID",
				"type":        "string",
			},
		},
		"required": []any{"task_id"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"agent_id": map[string]any{
				"type": "string",
			},
			"id": map[string]any{
				"type": "string",
			},
			"invoked_by_agent_id": map[string]any{
				"type": "string",
			},
			"kind": map[string]any{
				"type": "string",
			},
			"name": map[string]any{
				"type": "string",
			},
			"origin_task_id": map[string]any{
				"type": "string",
			},
			"status": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"id", "kind", "name", "agent_id", "invoked_by_agent_id", "status"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for ListBackground.
func (ListBackground) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties":           map[string]any{},
		"type":                 "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"work": map[string]any{
				"items": map[string]any{
					"additionalProperties": false,
					"properties": map[string]any{
						"agent_id": map[string]any{
							"type": "string",
						},
						"id": map[string]any{
							"type": "string",
						},
						"invoked_by_agent_id": map[string]any{
							"type": "string",
						},
						"kind": map[string]any{
							"type": "string",
						},
						"name": map[string]any{
							"type": "string",
						},
						"origin_task_id": map[string]any{
							"type": "string",
						},
						"status": map[string]any{
							"type": "string",
						},
					},
					"required": []any{"id", "kind", "name", "agent_id", "invoked_by_agent_id", "status"},
					"type":     "object",
				},
				"type": []any{"array", "null"},
			},
		},
		"required": []any{"work"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for CancelBackground.
func (CancelBackground) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"id": map[string]any{
				"description": "Background work ID",
				"type":        "string",
			},
		},
		"required": []any{"id"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"agent_id": map[string]any{
				"type": "string",
			},
			"id": map[string]any{
				"type": "string",
			},
			"invoked_by_agent_id": map[string]any{
				"type": "string",
			},
			"kind": map[string]any{
				"type": "string",
			},
			"name": map[string]any{
				"type": "string",
			},
			"origin_task_id": map[string]any{
				"type": "string",
			},
			"status": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"id", "kind", "name", "agent_id", "invoked_by_agent_id", "status"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for Shell.
func (Shell) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"command": map[string]any{
				"description": "Shell command with host access",
				"type":        "string",
			},
		},
		"required": []any{"command"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"exit_code": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
			"stderr": map[string]any{
				"type": "string",
			},
			"stderr_truncated": map[string]any{
				"type": "boolean",
			},
			"stdout": map[string]any{
				"type": "string",
			},
			"stdout_truncated": map[string]any{
				"type": "boolean",
			},
		},
		"required": []any{"stdout", "stderr", "exit_code", "stdout_truncated", "stderr_truncated"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for Glob.
func (Glob) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"cursor": map[string]any{
				"description": "Opaque next_cursor from the previous page; keep other query arguments unchanged",
				"type":        "string",
			},
			"limit": map[string]any{
				"description": "Maximum paths; default and host cap 1,000 unless configured otherwise",
				"minimum":     json.Number("1"),
				"type":        "integer",
			},
			"path": map[string]any{
				"description": "Absolute or session-relative directory; default .",
				"type":        "string",
			},
			"pattern": map[string]any{
				"description": "Glob pattern, for example **/*.go or /tmp/**/*.go",
				"type":        "string",
			},
		},
		"required": []any{"pattern"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"next_cursor": map[string]any{
				"anyOf": []any{map[string]any{
					"type": "string",
				}, map[string]any{
					"type": "null",
				}},
			},
			"paths": map[string]any{
				"items": map[string]any{
					"type": "string",
				},
				"type": []any{"array", "null"},
			},
			"truncated": map[string]any{
				"type": "boolean",
			},
		},
		"required": []any{"paths", "truncated", "next_cursor"},
		"type":     "object",
	}
}

// ConfigureDefinition supplies the explicit validation contract for ReadFile.
func (ReadFile) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"cursor": map[string]any{
				"description": "Opaque continuation; omit start_line and end_line when supplied",
				"type":        "string",
			},
			"end_line": map[string]any{
				"description": "Last line, inclusive; omission selects a 2,000-line page",
				"minimum":     json.Number("1"),
				"type":        "integer",
			},
			"path": map[string]any{
				"description": "Absolute or session-relative file path",
				"type":        "string",
			},
			"start_line": map[string]any{
				"description": "First line, inclusive; default 1",
				"minimum":     json.Number("1"),
				"type":        "integer",
			},
		},
		"required": []any{"path"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"end_line": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
			"next_cursor": map[string]any{
				"anyOf": []any{map[string]any{
					"type": "string",
				}, map[string]any{
					"type": "null",
				}},
			},
			"next_line": map[string]any{
				"anyOf": []any{map[string]any{
					"maximum": json.Number("9223372036854775807"),
					"minimum": json.Number("-9223372036854775808"),
					"type":    "integer",
				}, map[string]any{
					"type": "null",
				}},
			},
			"path": map[string]any{
				"type": "string",
			},
			"start_line": map[string]any{
				"maximum": json.Number("9223372036854775807"),
				"minimum": json.Number("-9223372036854775808"),
				"type":    "integer",
			},
			"text": map[string]any{
				"type": "string",
			},
			"truncated": map[string]any{
				"type": "boolean",
			},
		},
		"required": []any{"path", "text", "start_line", "end_line", "truncated", "next_line", "next_cursor"},
		"type":     "object",
	}
}
