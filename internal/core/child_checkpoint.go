package core

import (
	"bytes"
	"encoding/json"
	"fmt"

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

func LoadChild(dc starriver.DataContext, id string) (*ChildCheckpoint, error) {
	if dc.Pipeline().GetTaskStatus(id) != starriver.TaskStatusBlocked {
		return nil, nil
	}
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
			return nil, fmt.Errorf("%w: restore task %q: %w", ErrCheckpoint, id, err)
		}
	default:
		return nil, fmt.Errorf("%w: missing data for blocked task %q", ErrCheckpoint, id)
	}
	var cp ChildCheckpoint
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&cp); err != nil {
		return nil, fmt.Errorf("%w: restore task %q: %w", ErrCheckpoint, id, err)
	}
	if len(cp.State) == 0 || (len(cp.Snapshot) == 0) == (len(cp.JSON) == 0) {
		return nil, fmt.Errorf("%w: invalid data for task %q", ErrCheckpoint, id)
	}
	if len(cp.JSON) != 0 {
		cp.Snapshot = cp.JSON
	}
	return &cp, nil
}

func BlockChild(dc starriver.DataContext, child starriver.Result, results []map[string]any) starriver.Response {
	policy, _ := dc.Context().Value(childOptionsKey{}).(childOptions)
	cp := ChildCheckpoint{State: child.State, Results: results}
	if policy.inlineJSON {
		cp.JSON = child.Snapshot
	} else {
		cp.Snapshot = child.Snapshot
	}
	encoded, err := json.Marshal(cp)
	if err != nil {
		return helper.NewErrorResponse(fmt.Errorf("%w: save child: %w", ErrCheckpoint, err))
	}
	var payload any = json.RawMessage(encoded)
	if !policy.inlineJSON {
		payload = string(encoded)
	}
	return helper.NewBlockedDataResponse(map[string]any{childKey: payload})
}
