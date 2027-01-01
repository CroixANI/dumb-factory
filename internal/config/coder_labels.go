package config

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	CoderLabelModel  = "model"
	CoderLabelEffort = "effort"
)

const maxCoderLabelLength = 50

var coderLabelValueRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+-]*$`)

type CoderPair struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

func (p CoderPair) value(field string) string {
	if field == CoderLabelModel {
		return p.Model
	}
	return p.Effort
}

type CoderLabelError struct {
	Issue  int
	Field  string
	Reason string
}

func (e *CoderLabelError) Error() string {
	return fmt.Sprintf("issue #%d: coder %s label: %s", e.Issue, e.Field, e.Reason)
}

func (c *Config) CoderLabelsEnabled() bool {
	return c.CoderLabelPairs != nil
}

func validateCoderLabelPairs(pairs []CoderPair) error {
	if pairs == nil {
		return nil
	}
	if len(pairs) == 0 {
		return errors.New("coder_label_pairs must list at least one pair or be omitted")
	}
	seen := make(map[CoderPair]bool, len(pairs))
	for i, pair := range pairs {
		if pair.Model == "" && pair.Effort == "" {
			return fmt.Errorf("coder_label_pairs[%d] must set model, effort or both", i)
		}
		for _, field := range []string{CoderLabelModel, CoderLabelEffort} {
			if err := validateCoderLabelValue(field, pair.value(field)); err != nil {
				return fmt.Errorf("coder_label_pairs[%d]: %w", i, err)
			}
		}
		if seen[pair] {
			return fmt.Errorf("coder_label_pairs[%d] repeats an earlier pair", i)
		}
		seen[pair] = true
	}
	for _, field := range []string{CoderLabelModel, CoderLabelEffort} {
		if err := validateCanonicalNames(pairs, field); err != nil {
			return err
		}
	}
	return nil
}

func validateCoderLabelValue(field, value string) error {
	if value == "" {
		return nil
	}
	if !coderLabelValueRe.MatchString(value) || len(field)+1+len(value) > maxCoderLabelLength {
		return fmt.Errorf("%s %q cannot form a valid %s:<value> label", field, value, field)
	}
	return nil
}

func validateCanonicalNames(pairs []CoderPair, field string) error {
	names := make(map[string]string)
	for _, pair := range pairs {
		value := pair.value(field)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if earlier, ok := names[key]; ok && earlier != value {
			return fmt.Errorf("coder_label_pairs %s values %q and %q differ only in letter case", field, earlier, value)
		}
		names[key] = value
	}
	return nil
}

func (c *Config) CoderForIssue(issue int, labels []string) (AgentConfig, error) {
	coder, _, err := c.AssignCoder(c.Coder.ResolvedCoder(), issue, labels)
	return coder, err
}

func (c *Config) AssignCoder(coder AgentConfig, issue int, labels []string) (assigned AgentConfig, labelled bool, err error) {
	if !c.CoderLabelsEnabled() {
		return coder, false, nil
	}
	requested := make(map[string]string, 2)
	for _, label := range labels {
		key, raw, ok := strings.Cut(label, ":")
		if !ok {
			continue
		}
		field := strings.ToLower(key)
		if field != CoderLabelModel && field != CoderLabelEffort {
			continue
		}
		value, err := c.canonicalCoderValue(field, strings.TrimSpace(raw))
		if err != nil {
			return AgentConfig{}, false, &CoderLabelError{Issue: issue, Field: field, Reason: err.Error()}
		}
		if earlier, ok := requested[field]; ok && earlier != value {
			return AgentConfig{}, false, &CoderLabelError{Issue: issue, Field: field,
				Reason: fmt.Sprintf("conflicting values %q and %q", earlier, value)}
		}
		requested[field] = value
	}
	if len(requested) == 0 {
		return coder, false, nil
	}
	if startup := c.Coder.ResolvedCoder().Provider; coder.Provider != startup {
		return AgentConfig{}, false, &CoderLabelError{Issue: issue, Field: requestedFields(requested),
			Reason: fmt.Sprintf("the current coder provider %q is not %q, the startup provider that coder_label_pairs covers", coder.Provider, startup)}
	}
	pair := CoderPair{Model: coder.Model, Effort: coder.Effort}
	if model, ok := requested[CoderLabelModel]; ok {
		pair.Model = model
	}
	if effort, ok := requested[CoderLabelEffort]; ok {
		pair.Effort = effort
	}
	if !c.coderPairAllowed(pair) {
		return AgentConfig{}, false, &CoderLabelError{Issue: issue, Field: requestedFields(requested),
			Reason: fmt.Sprintf("pair model %q and effort %q is not in coder_label_pairs", pair.Model, pair.Effort)}
	}
	coder.Model = pair.Model
	coder.Effort = pair.Effort
	return coder, true, nil
}

func (c *Config) canonicalCoderValue(field, value string) (string, error) {
	if value == "" {
		return "", errors.New("empty value")
	}
	for _, pair := range c.CoderLabelPairs {
		if candidate := pair.value(field); candidate != "" && strings.EqualFold(candidate, value) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("unknown value %q", value)
}

func (c *Config) coderPairAllowed(pair CoderPair) bool {
	for _, allowed := range c.CoderLabelPairs {
		if allowed == pair {
			return true
		}
	}
	return false
}

func requestedFields(requested map[string]string) string {
	_, model := requested[CoderLabelModel]
	_, effort := requested[CoderLabelEffort]
	switch {
	case model && effort:
		return "model and effort"
	case model:
		return CoderLabelModel
	}
	return CoderLabelEffort
}
