package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/dag"
	"github.com/thanksloving/starriver/internal/observe"
)

// The empty node ID is reserved by the builder. Keeping metadata in node
// storage makes the checkpoint work with any SharedDataStore codec.
const checkpointKey = "starriver.execution"
const checkpointVersion = 2

var ErrCheckpoint = errors.New("pipeline checkpoint error")

type checkpoint struct {
	Version    int
	Definition string
	Tasks      map[string]dag.TaskState
	Errors     map[string]string
	ErrorKinds map[string]string `json:",omitempty"`
	TraceID    string            `json:",omitempty"`
	Running    bool              `json:",omitempty"`
}

func fingerprint(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// JSON stores restore structs as maps. Normalize key order without rounding
// dynamic numbers. Definition fingerprints retain their original encoding.
func inputDigest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var normalized any
	if err := decoder.Decode(&normalized); err != nil {
		return "", err
	}
	return fingerprint(normalized)
}

func (p *pipeline) checkpoint(dc starriver.DataContext, tasks map[string]dag.TaskState, running bool) ([]byte, error) {
	digest, err := fingerprint(p.definition)
	if err != nil {
		return nil, err
	}
	cp := checkpoint{Version: checkpointVersion, Running: running, Definition: digest, Tasks: tasks, Errors: make(map[string]string)}
	// Children inherit the active trace. Only the root needs to save its ID.
	cp.TraceID = p.traceID
	if trace, ok := observe.TraceFromContext(dc.Context()); ok && trace.ParentSpanID == "" {
		cp.TraceID = trace.TraceID
	}
	for id, t := range tasks {
		if t.Err != nil && !t.Pass && !t.Handled {
			cp.Errors[id] = t.Err.Error()
			if kind := errorKind(t.Err); kind != "" {
				if cp.ErrorKinds == nil {
					cp.ErrorKinds = make(map[string]string)
				}
				cp.ErrorKinds[id] = kind
			}
		}
	}
	data, err := json.Marshal(cp)
	if err != nil {
		return nil, err
	}
	dc.SetCurrentNodeData("", map[string]any{checkpointKey: string(data)})
	return dc.Marshal()
}

// Rebuild verifies the state and the store together before applying overrides.
func Rebuild(ctx context.Context, conf starriver.PipelineConf, states map[string]starriver.TaskStatus,
	store starriver.SharedDataStore, initial map[string]any,
	opts ...ContextOption) (starriver.DataContext, starriver.Pipeline, error) {
	p, err := newCompiler().build(conf, nil)
	if err != nil {
		return nil, nil, err
	}
	if err := p.restore(ctx, states, store, false); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrCheckpoint, err)
	}
	opts = append(opts, SetSharedDataStore(store))
	return NewDataContext(ctx, p, initial, opts...), p, nil
}

func (p *pipeline) restore(ctx context.Context, states map[string]starriver.TaskStatus, store starriver.SharedDataStore, running bool) error {
	if store == nil || len(states) != len(p.configs) {
		return fmt.Errorf("missing snapshot or incomplete task state")
	}
	raw, exists := store.GetDependNodeValue(ctx, "", checkpointKey)
	var cp checkpoint
	if !exists {
		legacy, ok := store.(interface{ HasLegacySnapshot() bool })
		if running || !ok || !legacy.HasLegacySnapshot() {
			return errors.New("missing checkpoint metadata")
		}
	} else {
		data, ok := raw.(string)
		if !ok {
			return fmt.Errorf("invalid checkpoint data")
		}
		if err := json.Unmarshal([]byte(data), &cp); err != nil {
			return err
		}
		if cp.Running != running {
			return errors.New("checkpoint progress does not match run status")
		}
		if cp.Version != 1 && cp.Version != checkpointVersion {
			return fmt.Errorf("unsupported checkpoint version %d", cp.Version)
		}
		digest, err := fingerprint(p.definition)
		if err != nil {
			return err
		}
		if cp.Definition != digest || len(cp.Tasks) != len(states) {
			return fmt.Errorf("checkpoint does not match pipeline definition")
		}
	}
	tasks := make(map[string]dag.TaskState, len(states))
	blocked := false
	for id, status := range states {
		cfg, ok := p.configs[id]
		if !ok {
			return fmt.Errorf("unknown task %q in checkpoint", id)
		}
		if status == starriver.TaskStatusBlocked {
			blocked = true
		}
		if !exists {
			task, err := legacyTask(status, cfg)
			if err != nil {
				return fmt.Errorf("legacy task %q: %w", id, err)
			}
			tasks[id] = task
			continue
		}
		task, ok := cp.Tasks[id]
		if !ok || task.Status != status {
			return fmt.Errorf("checkpoint state mismatch for task %q", id)
		}
		switch status {
		case starriver.TaskStatusBlocked, starriver.TaskStatusInit, starriver.TaskStatusSkipped, starriver.TaskStatusSuccess, starriver.TaskStatusFailure:
		default:
			return fmt.Errorf("invalid checkpoint status for task %q", id)
		}
		pending := status == starriver.TaskStatusBlocked || (running && status == starriver.TaskStatusInit)
		if task.Retries != 0 && (!pending || cfg.Retry == nil || task.Retries < 0 || task.Retries > cfg.Retry.MaxRetries) {
			return fmt.Errorf("invalid retry count for task %q", id)
		}
		if task.RetryAt != nil && (!running || task.Retries <= 0) {
			return fmt.Errorf("invalid retry time for task %q", id)
		}
		if msg, ok := cp.Errors[id]; ok {
			task.Err = restoreError(msg, cp.ErrorKinds[id])
		}
		tasks[id] = task
	}
	if !blocked && !running {
		return errors.New("checkpoint has no blocked tasks")
	}
	p.traceID = cp.TraceID
	p.execution = dag.NewExecution(tasks, p.configs)
	if !running || blocked {
		p.status = starriver.PipelineStatusBlocked
	}
	p.execution.Recovering = running
	return nil
}

// Retain the public failure semantics even when an earlier worker's
// concrete error type is unavailable after a process restart.
func errorKind(err error) string {
	// Retryable and Timeout can be implemented by application code.
	defer func() { _ = recover() }()
	var marker starriver.RetryableError
	var timed interface{ Timeout() bool }
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timed) && timed.Timeout():
		return "timeout"
	case errors.As(err, &marker):
		if marker.Retryable() {
			return "transient"
		}
		return "permanent"
	}
	return ""
}

func restoreError(msg, kind string) error {
	switch kind {
	case "canceled":
		return componentError{message: msg, cause: context.Canceled}
	case "timeout":
		return componentError{message: msg, cause: context.DeadlineExceeded}
	case "transient":
		return starriver.Transient(errors.New(msg))
	case "permanent":
		return starriver.Permanent(errors.New(msg))
	}
	return errors.New(msg)
}

// Earlier snapshots stored only task statuses. Do not guess ambiguous
// decisions or silently drop an unresolved failure.
func legacyTask(status starriver.TaskStatus, cfg starriver.TaskConfigure) (dag.TaskState, error) {
	task := dag.TaskState{Status: status}
	switch status {
	case starriver.TaskStatusSuccess:
		task.Pass = true
	case starriver.TaskStatusSkipped:
		if cfg.SkipExecution {
			return task, errors.New("missing skip decision")
		}
	case starriver.TaskStatusFailure:
		if !cfg.AlwaysPass {
			return task, errors.New("missing failure decision")
		}
		task.Pass = true
	case starriver.TaskStatusInit, starriver.TaskStatusBlocked:
	default:
		return task, fmt.Errorf("invalid task status %q", status)
	}
	return task, nil
}
