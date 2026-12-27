package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

const childKey = "__starriver_child"

// The number of completed iterations is the index to resume. Only the
// default codec embeds a JSON tree. Other codecs require byte-for-byte data.
type ChildCheckpoint struct {
	State    map[string]starriver.TaskStatus
	Snapshot []byte          `json:",omitempty"`
	JSON     json.RawMessage `json:",omitempty"`
	Results  []map[string]any
}

func loadChild(dc starriver.DataContext, id string, dest any) error {
	raw, _ := dc.GetDependNodeValue(id, childKey)
	var encoded []byte
	switch value := raw.(type) {
	case string: // v1 and custom codecs
		encoded = []byte(value)
	case json.RawMessage: // in-memory resume
		encoded = value
	case map[string]any:
		var err error
		encoded, err = json.Marshal(value)
		if err != nil {
			return fmt.Errorf("%w: restore task %q: %w", ErrCheckpoint, id, err)
		}
	default:
		return fmt.Errorf("%w: missing data for blocked task %q", ErrCheckpoint, id)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(dest); err != nil {
		return fmt.Errorf("%w: restore task %q: %w", ErrCheckpoint, id, err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("%w: trailing data for task %q", ErrCheckpoint, id)
	}
	return nil
}

func (cp *ChildCheckpoint) restore(id string) error {
	if cp == nil || len(cp.State) == 0 || (len(cp.Snapshot) == 0) == (len(cp.JSON) == 0) {
		return fmt.Errorf("%w: invalid data for task %q", ErrCheckpoint, id)
	}
	if len(cp.JSON) != 0 {
		cp.Snapshot = cp.JSON
	}
	return nil
}

func LoadChild(dc starriver.DataContext, id string) (*ChildCheckpoint, error) {
	if dc.Pipeline().GetTaskStatus(id) != starriver.TaskStatusBlocked {
		return nil, nil
	}
	var cp ChildCheckpoint
	if err := loadChild(dc, id, &cp); err != nil {
		return nil, err
	}
	if err := cp.restore(id); err != nil {
		return nil, err
	}
	return &cp, nil
}

func BlockChild(dc starriver.DataContext, child starriver.Result, results []map[string]any) starriver.Response {
	policy, _ := dc.Context().Value(childOptionsKey{}).(childOptions)
	cp := childData(child, policy.inlineJSON)
	cp.Results = results
	return blocked(cp, policy.inlineJSON)
}

func childData(child starriver.Result, inline bool) *ChildCheckpoint {
	cp := &ChildCheckpoint{State: child.State}
	if inline {
		cp.JSON = child.Snapshot
	} else {
		cp.Snapshot = child.Snapshot
	}
	return cp
}

func blocked(cp any, inline bool) starriver.Response {
	encoded, err := json.Marshal(cp)
	if err != nil {
		return helper.NewErrorResponse(fmt.Errorf("%w: save child: %w", ErrCheckpoint, err))
	}
	var payload any = json.RawMessage(encoded)
	if !inline {
		payload = string(encoded)
	}
	return helper.NewBlockedDataResponse(map[string]any{childKey: payload})
}
