package history

import (
	"context"
	"errors"
	"fmt"
	"os"

	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/internal/core"
	"github.com/thanksloving/starriver/internal/observe"
)

// Run starts a new, uniquely identified execution. IDs are 1–96 ASCII
// letters, digits, dots, dashes or underscores and must start alphanumeric.
// History owns the request ID and shared JSON store. Logger, tracer and
// observer options work as in flow.NewDataContext.
func (s *Store) Run(ctx context.Context, id string, conf starriver.PipelineConf, initial map[string]any, opts ...flow.ContextOption) starriver.Result {
	return s.execute(ctx, id, conf, initial, false, opts)
}

// Resume continues a blocked run or recovers an interrupted process. Supply
// the same definition and optional shared-data overrides. Work in flight at
// interruption may be executed again. Use idempotent external operations.
func (s *Store) Resume(ctx context.Context, id string, conf starriver.PipelineConf, overrides map[string]any, opts ...flow.ContextOption) starriver.Result {
	return s.execute(ctx, id, conf, overrides, true, opts)
}

func failure(err error) starriver.Result {
	return starriver.Result{Status: starriver.PipelineStatusFailure, Error: err}
}

func (s *Store) execute(ctx context.Context, id string, conf starriver.PipelineConf, data map[string]any, resume bool, opts []flow.ContextOption) starriver.Result {
	if err := ctx.Err(); err != nil {
		return failure(err)
	}
	lock, err := s.lock(id)
	if err != nil {
		return failure(err)
	}
	defer lock.Close()
	now := time.Now().UTC()
	journal := core.Journal{ID: id}
	var e *entry
	if resume {
		e, err = s.read(id)
		if err != nil {
			return failure(err)
		}
		if e.Status != Running && e.Status != starriver.PipelineStatusBlocked {
			return failure(fmt.Errorf("%w: %s", ErrNotResumable, id))
		}
		journal.Resume = &core.Progress{State: e.State, Snapshot: e.Snapshot, Running: e.Status == Running, Children: e.Children, Loops: e.Loops}
		if e.Status == Running {
			e.Sessions[len(e.Sessions)-1].Status = Interrupted
		}
	} else {
		path, _ := s.path(id)
		if _, err := os.Lstat(path); err == nil {
			return failure(fmt.Errorf("%w: %s", ErrExists, id))
		} else if !errors.Is(err, os.ErrNotExist) {
			return failure(err)
		}
		e = &entry{Version: formatVersion}
		e.Summary = Summary{ID: id, Pipeline: conf.Name, CreatedAt: now}
	}
	e.Status = Running
	e.Sessions = append(e.Sessions, Session{Status: Running, StartedAt: now})

	journal.Log = observe.NewLog(e.Events)
	committed := false
	journal.Save = func(progress core.Progress, advanced bool) error {
		committed = committed || advanced
		e.Loops = progress.Loops
		e.Events = journal.Log.Events()
		e.State, e.Snapshot, e.Children = progress.State, progress.Snapshot, progress.Children
		return s.save(e)
	}
	result, err := core.RunDurable(ctx, conf, data, journal, opts...)
	if err != nil {
		return failure(err)
	}
	// Rejecting overrides is not a terminal workflow failure. Before any
	// new task commits, roll back to the exact revision we opened. Otherwise
	// retain the newest running checkpoint so successful siblings survive.
	if resume && (errors.Is(result.Error, flow.ErrCheckpoint) || errors.Is(result.Error, flow.ErrChildSetup)) {
		if !committed {
			path, _ := s.path(id)
			if err := writeAtomic(path, e.original); err != nil {
				return failure(errors.Join(result.Error, fmt.Errorf("%w: restore prior revision: %w", flow.ErrCheckpoint, err)))
			}
		}
		return result
	}
	// The root observer is drained before Run returns.
	e.Events = journal.Log.Events()
	e.State, e.Snapshot, e.Data = result.State, result.Snapshot, result.Data
	e.Children = nil
	if result.Status != starriver.PipelineStatusBlocked {
		e.Loops = nil
	}
	e.Status = result.Status
	if result.Error != nil {
		e.Error = result.Error.Error()
	}
	end := time.Now().UTC()
	last := &e.Sessions[len(e.Sessions)-1]
	last.Status, last.FinishedAt = result.Status, &end
	if err := s.save(e); err != nil {
		return failure(errors.Join(result.Error, fmt.Errorf("%w: finalize run %q: %w", flow.ErrCheckpoint, id, err)))
	}
	return result
}
