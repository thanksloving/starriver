package starriver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"gopkg.in/yaml.v3"
)

type (
	PipelineConf struct {
		Name        string                 `yaml:"name" json:"name"`
		Concurrency *int                   `yaml:"concurrency" json:"concurrency"`
		Result      []string               `yaml:"result" json:"result"`
		Timeout     *time.Duration         `yaml:"timeout" json:"timeout"`
		Env         map[string]interface{} `yaml:"env" json:"env"`
		Pipeline    []Task                 `yaml:"pipeline" json:"pipeline"`
	}

	Task struct {
		ID        string        `yaml:"task" json:"task"`
		Name      string        `yaml:"name" json:"name"`
		Namespace *string       `yaml:"namespace" json:"namespace"`
		Config    TaskConfigure `yaml:"config" json:"config"`
		Depends   []Depend      `yaml:"depends" json:"depends"`
	}

	Depend struct {
		ID         string                 `yaml:"task" json:"task"`
		Condition  *Condition             `yaml:"condition" json:"condition"`
		Properties map[string]interface{} `yaml:"properties" json:"properties"`
	}
	Condition = struct {
		Key      string            `yaml:"key" json:"key"`
		Value    interface{}       `yaml:"value" json:"value"`
		Operator ConditionOperator `yaml:"operator" json:"operator"`
	}
)

// Accept the original documented "type" spelling as well as "operator".
// Keep the public Condition type identical to the original anonymous struct.
type dependWire struct {
	Extra      map[string]any `yaml:",inline" json:"-"`
	ID         string         `yaml:"task" json:"task"`
	Properties map[string]any `yaml:"properties" json:"properties"`
	Condition  *struct {
		Condition `yaml:",inline"`
		Extra     map[string]any    `yaml:",inline" json:"-"`
		Type      ConditionOperator `yaml:"type" json:"type"`
	} `yaml:"condition" json:"condition"`
}

func (d *Depend) decode(w dependWire) error {
	// A dropped dependency field can turn a gated task into an unconditional
	// one. Keep arbitrary user data under properties and condition.value.
	for key := range w.Extra {
		return fmt.Errorf("unknown dependency field %q", key)
	}
	*d = Depend{ID: w.ID, Properties: w.Properties}
	if c := w.Condition; c != nil {
		for key := range c.Extra {
			return fmt.Errorf("unknown condition field %q", key)
		}
		if c.Operator != "" && c.Type != "" && c.Operator != c.Type {
			return fmt.Errorf("conflicting condition operator and type")
		}
		if c.Operator == "" {
			c.Operator = c.Type
		}
		d.Condition = &c.Condition
	}
	return nil
}

func (d *Depend) UnmarshalYAML(n *yaml.Node) error {
	var w dependWire
	if err := n.Decode(&w); err != nil {
		return err
	}
	return d.decode(w)
}

func (d *Depend) UnmarshalJSON(data []byte) error {
	var w dependWire
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&w); err != nil {
		return err
	}
	return d.decode(w)
}

// JSON accepts both Go duration strings and the original integer nanoseconds.
type duration time.Duration

func (d *duration) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return err
		}
		*d = duration(parsed)
		return nil
	}
	return json.Unmarshal(data, (*time.Duration)(d))
}

func (p *PipelineConf) UnmarshalJSON(data []byte) error {
	type plain PipelineConf
	wire := struct {
		*plain
		Timeout *duration `json:"timeout"`
	}{(*plain)(p), (*duration)(p.Timeout)}
	if err := decodeConfig(data, &wire); err != nil {
		return err
	}
	p.Timeout = (*time.Duration)(wire.Timeout)
	return nil
}

func (t *TaskConfigure) UnmarshalJSON(data []byte) error {
	type plain TaskConfigure
	wire := struct {
		*plain
		Timeout *duration `json:"timeout"`
	}{(*plain)(t), (*duration)(t.Timeout)}
	if err := decodeConfig(data, &wire); err != nil {
		return err
	}
	t.Timeout = (*time.Duration)(wire.Timeout)
	return nil
}

// Keep numbers in dynamic literals, edge properties and nested configs exact.
func decodeConfig(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(dst)
}

// UnmarshalJSON accepts the same duration forms as the task timeout.
func (p *RetryPolicy) UnmarshalJSON(data []byte) error {
	type plain RetryPolicy
	wire := struct {
		*plain
		InitialDelay   duration `json:"initial_delay"`
		MaxDelay       duration `json:"max_delay"`
		AttemptTimeout duration `json:"attempt_timeout"`
	}{(*plain)(p), duration(p.InitialDelay), duration(p.MaxDelay), duration(p.AttemptTimeout)}
	// A misspelled error filter could cause unintended repeated calls.
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	p.InitialDelay = time.Duration(wire.InitialDelay)
	p.MaxDelay = time.Duration(wire.MaxDelay)
	p.AttemptTimeout = time.Duration(wire.AttemptTimeout)
	return nil
}

// UnmarshalYAML rejects fractional counts before yaml.v3 truncates them to int.
func (p *RetryPolicy) UnmarshalYAML(n *yaml.Node) error {
	var fields struct {
		MaxRetries yaml.Node `yaml:"max_retries"`
	}
	if err := n.Decode(&fields); err != nil {
		return err
	}
	if v := fields.MaxRetries; v.Kind != 0 && v.ShortTag() != "!!int" {
		return fmt.Errorf("retry.max_retries must be an integer")
	}
	type plain RetryPolicy
	wire := struct {
		Policy plain          `yaml:",inline"`
		Extra  map[string]any `yaml:",inline"`
	}{Policy: plain(*p)}
	if err := n.Decode(&wire); err != nil {
		return err
	}
	for key := range wire.Extra {
		return fmt.Errorf("unknown retry field %q", key)
	}
	*p = RetryPolicy(wire.Policy)
	return nil
}
