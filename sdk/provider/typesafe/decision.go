package typesafe

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// DecisionRequest contains native shared state, named questions, and image assets.
// Content accepts JSON strings, objects, or arrays, preserving native numbers.
type DecisionRequest struct {
	State     json.RawMessage             `json:"state"`
	Questions map[string]DecisionQuestion `json:"questions"`
	Assets    map[string]DecisionAsset    `json:"assets,omitempty"`
}

// DecisionQuestion is a native tagged question. Type is noul, choice, score, or
// box. Instructions and criteria accept structured native JSON content. Choice
// criteria is an object; Score criteria is an ordered array; Noul criteria is an
// optional object keyed by true and false. Box has no criteria.
type DecisionQuestion struct {
	Type         string          `json:"type"`
	Instructions json.RawMessage `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

// DecisionAsset is a PNG or JPEG image encoded in a JSON request. Multipart
// uploads are not supported. Asset keys are referenced in native content.
type DecisionAsset struct {
	Type       string `json:"type"`
	Format     string `json:"format"`
	DataBase64 string `json:"data_base64"`
}

// DecisionResponse retains native answers and usage. Raw owns the complete wire
// response independently of the decoded fields, including unknown native fields.
type DecisionResponse struct {
	Model   string                    `json:"model"`
	Answers map[string]DecisionAnswer `json:"answers"`
	Usage   *DecisionUsage            `json:"usage"`
	Raw     json.RawMessage           `json:"-"`
}

// DecisionAnswer retains native fields for the variant identified by Type.
// Optional pointers distinguish absent values from explicit zero. Score is a
// weighted value and may fall between levels; Legend retains native level labels.
type DecisionAnswer struct {
	Type          string                     `json:"type"`
	Noul          *float64                   `json:"noul,omitempty"`
	Choice        *string                    `json:"choice,omitempty"`
	Score         *float64                   `json:"score,omitempty"`
	Box           *DecisionBox               `json:"box,omitempty"`
	Confidence    *float64                   `json:"confidence,omitempty"`
	Probabilities map[string]float64         `json:"probabilities,omitempty"`
	Legend        map[string]json.RawMessage `json:"legend,omitempty"`
}

// DecisionBox contains normalized image coordinates returned by a Box question.
type DecisionBox struct {
	Top    float64 `json:"top"`
	Bottom float64 `json:"bottom"`
	Left   float64 `json:"left"`
	Right  float64 `json:"right"`
}

// DecisionUsage preserves native counters without synthesizing totals.
type DecisionUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

func content(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && json.Valid(raw) && (raw[0] == '"' || raw[0] == '{' || raw[0] == '[')
}
func optionalContent(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || content(raw)
}

func (r DecisionRequest) validate(images bool) error {
	if !content(r.State) {
		return fmt.Errorf("state must be a JSON string, object, or array")
	}
	if len(r.Questions) == 0 {
		return fmt.Errorf("questions are required")
	}
	for name, q := range r.Questions {
		if !optionalContent(q.Instructions) {
			return fmt.Errorf("question %q requires instructions as a JSON string, object, or array", name)
		}
		switch q.Type {
		case "noul":
			if len(q.Criteria) > 0 && !bytes.Equal(bytes.TrimSpace(q.Criteria), []byte("null")) {
				var criteria map[string]json.RawMessage
				if json.Unmarshal(q.Criteria, &criteria) != nil || criteria == nil {
					return fmt.Errorf("question %q requires object criteria", name)
				}
				for key, value := range criteria {
					if (key != "true" && key != "false") || !optionalContent(value) {
						return fmt.Errorf("question %q has invalid noul criteria", name)
					}
				}
			}
		case "choice":
			var criteria map[string]json.RawMessage
			if json.Unmarshal(q.Criteria, &criteria) != nil || len(criteria) == 0 {
				return fmt.Errorf("question %q requires choice criteria", name)
			}
			for _, value := range criteria {
				if !optionalContent(value) {
					return fmt.Errorf("question %q has invalid choice criteria", name)
				}
			}
		case "score":
			var criteria []json.RawMessage
			if json.Unmarshal(q.Criteria, &criteria) != nil || len(criteria) < 1 || len(criteria) > 10 {
				return fmt.Errorf("question %q requires 1–10 score levels", name)
			}
			for _, value := range criteria {
				if !content(value) {
					return fmt.Errorf("question %q has invalid score level", name)
				}
			}
		case "box":
			if !images || len(r.Assets) == 0 {
				return fmt.Errorf("box questions require Images and image assets")
			}
			if len(q.Criteria) > 0 && !bytes.Equal(bytes.TrimSpace(q.Criteria), []byte("null")) {
				return fmt.Errorf("box questions cannot have criteria")
			}
		default:
			return fmt.Errorf("unsupported question type %q", q.Type)
		}
	}
	if len(r.Assets) > 0 && !images {
		return fmt.Errorf("image assets require Images")
	}
	for name, asset := range r.Assets {
		if name == "" || asset.Type != "image" || (asset.Format != "png" && asset.Format != "jpeg" && asset.Format != "jpg") || asset.DataBase64 == "" {
			return fmt.Errorf("invalid image asset %q", name)
		}
		if _, err := base64.StdEncoding.DecodeString(asset.DataBase64); err != nil {
			return fmt.Errorf("image asset %q has invalid base64", name)
		}
	}
	return nil
}

func (a DecisionAnswer) validate() error {
	switch a.Type {
	case "noul":
		if a.Noul == nil {
			return fmt.Errorf("missing noul")
		}
	case "choice":
		if a.Choice == nil || a.Probabilities == nil || a.Confidence == nil {
			return fmt.Errorf("incomplete choice")
		}
	case "score":
		if a.Score == nil || a.Probabilities == nil || a.Confidence == nil || a.Legend == nil {
			return fmt.Errorf("incomplete score")
		}
	case "box":
		if a.Box == nil {
			return fmt.Errorf("incomplete box")
		}
	}
	return nil
}
