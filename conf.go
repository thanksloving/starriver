package starriver

import (
	"bytes"
	"encoding/json"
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
	ID         string         `yaml:"task" json:"task"`
	Properties map[string]any `yaml:"properties" json:"properties"`
	Condition  *struct {
		Condition `yaml:",inline"`
		Type      ConditionOperator `yaml:"type" json:"type"`
	} `yaml:"condition" json:"condition"`
}

func (d *Depend) decode(w dependWire) {
	*d = Depend{ID: w.ID, Properties: w.Properties}
	if c := w.Condition; c != nil {
		if c.Operator == "" {
			c.Operator = c.Type
		}
		d.Condition = &c.Condition
	}
}

func (d *Depend) UnmarshalYAML(n *yaml.Node) error {
	var w dependWire
	if err := n.Decode(&w); err != nil {
		return err
	}
	d.decode(w)
	return nil
}

func (d *Depend) UnmarshalJSON(data []byte) error {
	var w dependWire
	if err := decodeConfig(data, &w); err != nil {
		return err
	}
	d.decode(w)
	return nil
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
