package core

import (
	"fmt"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

// Parallel iterations may block at different indices. A nil result alone
// cannot distinguish a pending child from a completed, suppressed failure.
type ParallelCheckpoint struct {
	Results []map[string]any
	Pending map[int]*ChildCheckpoint
	Items   string
}

func itemDigest(items []any) (string, error) {
	digest, err := inputDigest(items)
	if err != nil {
		return "", fmt.Errorf("%w: fingerprint loop items: %w", ErrCheckpoint, err)
	}
	return digest, nil
}

func LoadParallel(dc starriver.DataContext, id string, items []any) (*ParallelCheckpoint, error) {
	if dc.Pipeline().GetTaskStatus(id) != starriver.TaskStatusBlocked {
		return nil, nil
	}
	var cp ParallelCheckpoint
	if err := loadChild(dc, id, &cp); err != nil {
		return nil, err
	}
	digest, err := itemDigest(items)
	if err != nil {
		return nil, err
	}
	if len(cp.Pending) == 0 || len(cp.Results) != len(items) || digest != cp.Items {
		return nil, fmt.Errorf("%w: loop checkpoint does not match current items for %q", ErrCheckpoint, id)
	}
	for i, child := range cp.Pending {
		if i < 0 || i >= len(items) || cp.Results[i] != nil {
			return nil, fmt.Errorf("%w: invalid pending loop index %d", ErrCheckpoint, i)
		}
		if err := child.restore(id); err != nil {
			return nil, err
		}
	}
	return &cp, nil
}

func BlockParallel(dc starriver.DataContext, items []any, results []map[string]any, pending map[int]starriver.Result) starriver.Response {
	policy, _ := dc.Context().Value(childOptionsKey{}).(childOptions)
	digest, err := itemDigest(items)
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	cp := ParallelCheckpoint{Results: results, Items: digest, Pending: make(map[int]*ChildCheckpoint, len(pending))}
	for i, child := range pending {
		cp.Pending[i] = childData(child, policy.inlineJSON)
	}
	return blocked(cp, policy.inlineJSON)
}
