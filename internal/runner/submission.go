package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

const coderSubmissionSchema = `{"type":"object","additionalProperties":false,` + coderProperties + `,"required":["status","prUrl","summary"]}`
const reviewSubmissionSchema = reviewSchemaStart + `{"type":"string","enum":["critical","major","minor","suggestion"]}` + reviewSchemaEnd

// SubmissionTool binds MCP discovery and validation to the host-assigned role.
type SubmissionTool struct {
	name   string
	schema string
}

// SubmissionToolForRole selects the only tool available to the given attempt.
func SubmissionToolForRole(role string) (SubmissionTool, error) {
	switch role {
	case "coder":
		return SubmissionTool{"submit_result", coderSubmissionSchema}, nil
	case "reviewer":
		return SubmissionTool{"submit_review", reviewSubmissionSchema}, nil
	default:
		return SubmissionTool{}, errors.New("unknown submission role")
	}
}

// Name returns the MCP tool name.
func (t SubmissionTool) Name() string { return t.name }

// InputSchema returns the JSON Schema for the tool arguments.
func (t SubmissionTool) InputSchema() json.RawMessage { return json.RawMessage(t.schema) }

// Submission holds exactly one validated domain result on successful parsing.
type Submission struct {
	Coder  *CoderResult
	Review *ReviewResult
}

// Parse validates raw tools/call arguments without interpreting harness output.
func (t SubmissionTool) Parse(name string, arguments json.RawMessage) (Submission, error) {
	if name != t.name || t.name == "" {
		return Submission{}, errors.New("tool unavailable for this role")
	}
	if !utf8.Valid(arguments) || !json.Valid(arguments) {
		return Submission{}, errors.New("invalid submission JSON")
	}
	var shape submissionShape
	if err := json.Unmarshal(t.InputSchema(), &shape); err != nil {
		return Submission{}, fmt.Errorf("invalid submission schema: %w", err)
	}
	d := json.NewDecoder(bytes.NewReader(arguments))
	d.UseNumber()
	if err := shape.check(d); err != nil {
		return Submission{}, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &obj); err != nil {
		return Submission{}, err
	}
	if t.name == "submit_result" {
		r, err := validateCoderPayload(obj)
		return Submission{Coder: r}, err
	}
	r, err := validateReviewPayload(obj)
	return Submission{Review: r}, err
}

// The domain validators check required fields, scalar types, nullability and
// verdict consistency. Walk the advertised shape before decoding into maps so
// duplicate keys, unadvertised properties and enum values cannot slip through.
type submissionShape struct {
	Properties map[string]submissionShape
	Items      *submissionShape
	Enum       []string
}

func (s submissionShape) check(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch {
	case s.Properties != nil:
		if token != json.Delim('{') {
			return errors.New("expected submission object")
		}
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			field := key.(string) // object keys in valid JSON are strings
			prop, ok := s.Properties[field]
			if !ok || seen[field] {
				return errors.New("unknown or duplicate submission field")
			}
			seen[field] = true
			if err := prop.check(d); err != nil {
				return err
			}
		}
	case s.Items != nil:
		if token != json.Delim('[') {
			return errors.New("expected submission array")
		}
		for d.More() {
			if err := s.Items.check(d); err != nil {
				return err
			}
		}
	default:
		if _, ok := token.(json.Delim); ok {
			return errors.New("expected scalar submission field")
		}
		if value, _ := token.(string); s.Enum != nil && !slices.Contains(s.Enum, value) {
			return errors.New("invalid submission enum value")
		}
		return nil
	}
	_, err = d.Token()
	return err
}
