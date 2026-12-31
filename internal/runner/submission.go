package runner

import (
	"bytes"
	"dumb-factory/internal/jsonwire"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

type SubmissionEndpoint struct {
	SubmissionTool
	Submit func(json.RawMessage) error
}

type SubmissionTool struct {
	name   string
	schema string
}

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

func EditSubmissionTool() SubmissionTool {
	return SubmissionTool{"submit_result", editSchema}
}

func TurnSubmissionTool() SubmissionTool {
	return SubmissionTool{"submit_result", turnEditSchema}
}

func TurnSubmission(raw json.RawMessage) (string, json.RawMessage, error) {
	var fields map[string]json.RawMessage
	var id string
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || fields["result"] == nil ||
		json.Unmarshal(fields["attempt"], &id) != nil || len(id) != 32 ||
		!jsonwire.UniqueKeys(json.NewDecoder(bytes.NewReader(raw)), false, "result") {
		return "", nil, errors.New("invalid coder turn submission")
	}
	return id, fields["result"], nil
}

func (t SubmissionTool) Name() string { return t.name }

func (t SubmissionTool) InputSchema() json.RawMessage { return json.RawMessage(t.schema) }

type Submission struct {
	Coder  *CoderResult
	Review *ReviewResult
}

func (t SubmissionTool) Parse(name string, arguments json.RawMessage) (Submission, error) {
	if name != t.name || t.name == "" {
		return Submission{}, errors.New("tool unavailable for this role")
	}
	if t == TurnSubmissionTool() {
		_, result, err := TurnSubmission(arguments)
		if err != nil {
			return Submission{}, err
		}
		edit := EditSubmissionTool()
		return edit.Parse(name, result)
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
		if err != nil {
			return Submission{}, err
		}
		if t == EditSubmissionTool() {
			if err := r.parseEditFiles(obj["files"]); err != nil {
				return Submission{}, err
			}
		}
		return Submission{Coder: r}, nil
	}
	r, err := validateReviewPayload(obj)
	return Submission{Review: r}, err
}

func (r *CoderResult) parseEditFiles(raw json.RawMessage) error {
	if err := json.Unmarshal(raw, &r.Files); err != nil {
		return err
	}
	if r.PRUrl != nil || (r.Status == "success" && (r.Branch == nil || *r.Branch == "" || len(r.Files) == 0)) ||
		(r.Status == "failed" && len(r.Files) != 0) {
		return errors.New("invalid host edit result")
	}
	for _, path := range r.Files {
		if path == "" {
			return errors.New("empty edit path")
		}
	}
	return nil
}

type submissionShape struct {
	Required   []string
	Properties map[string]submissionShape
	Items      *submissionShape
	Enum       []string
}

func (s submissionShape) allows(value string) bool {
	return slices.Contains(s.Enum, value) || IsSuggestionSeverity(value) && slices.Contains(s.Enum, SeveritySuggestion)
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
			field := key.(string)
			prop, ok := s.Properties[field]
			if !ok || seen[field] {
				return errors.New("unknown or duplicate submission field")
			}
			seen[field] = true
			if err := prop.check(d); err != nil {
				return err
			}
		}
		for _, field := range s.Required {
			if !seen[field] {
				return fmt.Errorf("missing required submission field %q", field)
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
		if value, _ := token.(string); s.Enum != nil && !s.allows(value) {
			return errors.New("invalid submission enum value")
		}
		return nil
	}
	_, err = d.Token()
	return err
}
