package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/p1ngu/rmm/internal/models"
)

// Tasks and script checks run a library script and nothing else (RFC #349,
// models/library_script.go). What follows is the store's side of that: finding
// the scripts a set of tasks and checks run, and knowing which of them are still
// in use before one is taken away.

// ErrNoSuchScript is a task or script check that names a library script that
// does not exist.
var ErrNoSuchScript = errors.New("script_id: no such library script")

// ErrScriptInUse refuses to delete a library script that tasks or script checks
// still run: they would have nothing to run.
type ErrScriptInUse struct{ Tasks, Checks int }

func (e *ErrScriptInUse) Error() string {
	return fmt.Sprintf("%v: the script is run by %d task(s) and %d script check(s); point them at another script or delete them first", ErrConflict, e.Tasks, e.Checks)
}

func (e *ErrScriptInUse) Unwrap() error { return ErrConflict }

// ScriptUsage counts the tasks and the script checks that run a script.
func (s *Store) ScriptUsage(ctx context.Context, id string) (tasks, checks int, err error) {
	return scriptUsage(ctx, s.pool, id)
}

func scriptUsage(ctx context.Context, q dbQuerier, id string) (tasks, checks int, err error) {
	err = q.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM tasks WHERE script_id=$1),
		(SELECT count(*) FROM checks WHERE type=$2 AND config->>'script_id'=$1::uuid::text)`, id, models.CheckScript).Scan(&tasks, &checks)
	return tasks, checks, err
}

// DeleteScriptIfUnused deletes a library script, refusing when a task or a
// script check still runs it. The count and the delete share one transaction
// and the script row is locked first, so a task cannot start using the script
// between the two.
func (s *Store) DeleteScriptIfUnused(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM scripts WHERE id=$1 FOR UPDATE`, id); err != nil {
		return err
	}
	tasks, checks, err := scriptUsage(ctx, tx, id)
	if err != nil {
		return err
	}
	if tasks > 0 || checks > 0 {
		return &ErrScriptInUse{Tasks: tasks, Checks: checks}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM scripts WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TaskScriptSearchFields fetches only the visible library metadata needed
// for task search, without loading script bodies or variable declarations.
func (s *Store) TaskScriptSearchFields(ctx context.Context, tasks []models.Task, scoped bool) (map[string][]string, error) {
	ids := referencedScriptIDs(tasks, nil, nil)
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name, shell FROM scripts
		WHERE id = ANY($1::uuid[]) AND (NOT $2 OR NOT hidden_from_scoped)`, ids, scoped)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fields := make(map[string][]string, len(ids))
	for rows.Next() {
		var id, name, shell string
		if err := rows.Scan(&id, &name, &shell); err != nil {
			return nil, err
		}
		fields[id] = []string{name, shell}
	}
	return fields, rows.Err()
}

// ScriptsByID returns the library scripts with the given ids; one that does not
// exist is simply absent from the result.
func (s *Store) ScriptsByID(ctx context.Context, ids []string) ([]models.Script, error) {
	return scriptsByID(ctx, s.pool, ids)
}

func scriptsByID(ctx context.Context, q dbQuerier, ids []string) ([]models.Script, error) {
	if len(ids) == 0 {
		return []models.Script{}, nil
	}
	rows, err := q.Query(ctx, `SELECT `+scriptCols+` FROM scripts WHERE id::text = ANY($1::text[]) ORDER BY name, id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.Script{}
	for rows.Next() {
		sc, err := scanScript(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sc)
	}
	return out, rows.Err()
}

// referencedScriptIDs lists, without repeats, the library scripts a set of
// tasks and checks run.
func referencedScriptIDs(tasks, checkFailureTasks []models.Task, checks []models.Check) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, group := range [][]models.Task{tasks, checkFailureTasks} {
		for _, t := range group {
			if t.ScriptID != nil {
				add(*t.ScriptID)
			}
		}
	}
	for _, c := range checks {
		if c.Type != models.CheckScript {
			continue
		}
		if cfg, err := models.ParseScriptCheckConfig(c.Config); err == nil {
			add(cfg.ScriptID)
		}
	}
	return ids
}

// LibraryScriptFor loads the script a task or script check runs. A script that
// does not exist is ErrNoSuchScript. With switchedOn, a script nobody has
// reviewed is refused too (ErrScriptPending): what would run it on a schedule
// stays off until a person has read the code.
func (s *Store) LibraryScriptFor(ctx context.Context, id string, switchedOn bool) (*models.Script, error) {
	sc, err := s.GetScript(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrNoSuchScript
	}
	if err != nil {
		return nil, err
	}
	if switchedOn && models.ScriptAwaitingReview(sc) {
		return nil, ErrScriptPending
	}
	return sc, nil
}

// LibraryScriptForCheck is LibraryScriptFor for a script check, which cannot
// bind script variables: a script that declares any is refused
// (models.ErrCheckScriptVariables).
func (s *Store) LibraryScriptForCheck(ctx context.Context, id string, switchedOn bool) (*models.Script, error) {
	sc, err := s.LibraryScriptFor(ctx, id, switchedOn)
	if err != nil {
		return nil, err
	}
	if len(sc.Variables) > 0 {
		return nil, models.ErrCheckScriptVariables
	}
	return sc, nil
}

// SetScriptVisibility hides a script from users restricted to a scope, or shows
// it to them again. It is not an edit of the script: the content, its release
// and its signature are untouched, and updated_at stays, so a release or a
// signature being prepared on what was read is not made stale by it.
func (s *Store) SetScriptVisibility(ctx context.Context, id string, hidden bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE scripts SET hidden_from_scoped=$2 WHERE id=$1`, id, hidden)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
