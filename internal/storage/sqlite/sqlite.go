// Package sqlite stores tasks, task history, and agent session records in a
// SQLite database, implementing app.TaskStore.
//
// It uses modernc.org/sqlite, a pure-Go SQLite, so Londok needs no C
// toolchain. The database runs in WAL mode with a busy timeout so the CLI and
// the TUI can use it at the same time.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// migrations are applied in order; the database records how many ran.
// Existing entries must never change.
var migrations = []string{
	// 1: tasks, criteria, history, agent sessions.
	`CREATE TABLE tasks (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		project      TEXT NOT NULL,
		workspace    TEXT NOT NULL DEFAULT '',
		title        TEXT NOT NULL,
		description  TEXT NOT NULL DEFAULT '',
		state        TEXT NOT NULL,
		assignee     TEXT NOT NULL DEFAULT '',
		version      INTEGER NOT NULL,
		created_at   TEXT NOT NULL,
		updated_at   TEXT NOT NULL,
		completed_at TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX tasks_project ON tasks(project);
	CREATE TABLE task_criteria (
		task_id         INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		position        INTEGER NOT NULL,
		text            TEXT NOT NULL,
		process         TEXT NOT NULL DEFAULT '',
		checked         INTEGER NOT NULL DEFAULT 0,
		checked_at      TEXT NOT NULL DEFAULT '',
		run_process_id  TEXT NOT NULL DEFAULT '',
		run_state       TEXT NOT NULL DEFAULT '',
		run_exit_code   INTEGER,
		run_detail      TEXT NOT NULL DEFAULT '',
		run_at          TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (task_id, position)
	);
	CREATE TABLE task_events (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		task_id    INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		at         TEXT NOT NULL,
		kind       TEXT NOT NULL,
		from_state TEXT NOT NULL DEFAULT '',
		to_state   TEXT NOT NULL DEFAULT '',
		note       TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX task_events_task ON task_events(task_id);
	CREATE TABLE agent_sessions (
		provider_session_id TEXT PRIMARY KEY,
		agent_id    TEXT NOT NULL,
		provider    TEXT NOT NULL,
		project     TEXT NOT NULL,
		workspace   TEXT NOT NULL,
		agent       TEXT NOT NULL,
		task_id     INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
		started_at  TEXT NOT NULL,
		finished_at TEXT NOT NULL DEFAULT '',
		state       TEXT NOT NULL
	);
	CREATE INDEX agent_sessions_task ON agent_sessions(task_id);`,
	// 2: one Git worktree per task (its latest).
	`CREATE TABLE worktrees (
		task_id     INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
		project     TEXT NOT NULL,
		repo        TEXT NOT NULL,
		path        TEXT NOT NULL,
		project_dir TEXT NOT NULL,
		branch      TEXT NOT NULL,
		base_ref    TEXT NOT NULL,
		base_commit TEXT NOT NULL,
		state       TEXT NOT NULL,
		created_at  TEXT NOT NULL,
		removed_at  TEXT NOT NULL DEFAULT ''
	);`,
	// 3: task dependencies.
	`CREATE TABLE task_dependencies (
		task_id    INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		depends_on INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		PRIMARY KEY (task_id, depends_on)
	);`,
	// 4: the TUI's Workbench layout per workspace (ADR-027). The document is
	// the TUI's, versioned on its own; this table only keeps it.
	`CREATE TABLE ui_layouts (
		project    TEXT NOT NULL,
		workspace  TEXT NOT NULL,
		document   TEXT NOT NULL,
		updated_at INTEGER NOT NULL, -- Unix nanoseconds, of the change saved
		PRIMARY KEY (project, workspace)
	);`,
}

// Store implements app.TaskStore.
type Store struct {
	db *sql.DB
}

var _ app.TaskStore = (*Store)(nil)

// Open opens (creating if needed) the database at path and applies pending
// migrations. A database written by a newer Londok is refused.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open task database: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open task database %s: %w", path, err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var version int
	switch err := tx.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&version); {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (0)`); err != nil {
			return err
		}
	case err != nil:
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this Londok supports (%d)", version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, len(migrations)); err != nil {
		return err
	}
	return tx.Commit()
}

// Times are stored as UTC RFC 3339 text; the zero time is stored as "".
func encodeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func decodeTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// CreateTask stores t with a new ID and records its creation.
func (s *Store) CreateTask(ctx context.Context, t domain.Task) (domain.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, err
	}
	defer tx.Rollback()
	t.Version = 1
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks (project, workspace, title, description, state, assignee, version, created_at, updated_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.Project, t.Workspace, t.Title, t.Description, t.State, t.Assignee, t.Version,
		encodeTime(t.CreatedAt), encodeTime(t.UpdatedAt), encodeTime(t.CompletedAt))
	if err != nil {
		return domain.Task{}, fmt.Errorf("create task: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return domain.Task{}, err
	}
	t.ID = domain.TaskID(id)
	if err := writeCriteria(ctx, tx, t); err != nil {
		return domain.Task{}, err
	}
	created := domain.TaskEvent{TaskID: t.ID, At: t.CreatedAt, Kind: domain.TaskEventCreated, To: t.State, Note: t.Title}
	if err := writeEvents(ctx, tx, created); err != nil {
		return domain.Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Task{}, fmt.Errorf("create task: %w", err)
	}
	return t, nil
}

// UpdateTask saves t if nobody changed it since it was read.
func (s *Store) UpdateTask(ctx context.Context, t domain.Task, events ...domain.TaskEvent) (domain.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET workspace = ?, title = ?, description = ?, state = ?, assignee = ?,
		version = version + 1, updated_at = ?, completed_at = ? WHERE id = ? AND version = ?`,
		t.Workspace, t.Title, t.Description, t.State, t.Assignee,
		encodeTime(t.UpdatedAt), encodeTime(t.CompletedAt), t.ID, t.Version)
	if err != nil {
		return domain.Task{}, fmt.Errorf("update %s: %w", t.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return domain.Task{}, err
	} else if n == 0 {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id = ?)`, t.ID).Scan(&exists); err != nil {
			return domain.Task{}, err
		}
		if !exists {
			return domain.Task{}, fmt.Errorf("%s: %w", t.ID, app.ErrNotFound)
		}
		return domain.Task{}, fmt.Errorf("%s: %w", t.ID, app.ErrConflict)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_criteria WHERE task_id = ?`, t.ID); err != nil {
		return domain.Task{}, err
	}
	if err := writeCriteria(ctx, tx, t); err != nil {
		return domain.Task{}, err
	}
	if err := writeEvents(ctx, tx, events...); err != nil {
		return domain.Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Task{}, fmt.Errorf("update %s: %w", t.ID, err)
	}
	t.Version++
	return t, nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func writeCriteria(ctx context.Context, tx execer, t domain.Task) error {
	for i, c := range t.Criteria {
		var runPID, runState, runDetail, runAt string
		var exitCode *int
		if r := c.LastRun; r != nil {
			runPID, runState, runDetail, runAt, exitCode = string(r.ProcessID), string(r.State), r.Detail, encodeTime(r.At), r.ExitCode
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_criteria (task_id, position, text, process, checked, checked_at,
			run_process_id, run_state, run_exit_code, run_detail, run_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			t.ID, i, c.Text, c.Process, c.Checked, encodeTime(c.CheckedAt), runPID, runState, exitCode, runDetail, runAt); err != nil {
			return fmt.Errorf("save criteria of %s: %w", t.ID, err)
		}
	}
	return nil
}

func writeEvents(ctx context.Context, tx execer, events ...domain.TaskEvent) error {
	for _, ev := range events {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_events (task_id, at, kind, from_state, to_state, note) VALUES (?, ?, ?, ?, ?, ?)`,
			ev.TaskID, encodeTime(ev.At), ev.Kind, ev.From, ev.To, ev.Note); err != nil {
			return fmt.Errorf("record history of %s: %w", ev.TaskID, err)
		}
	}
	return nil
}

const taskColumns = `id, project, workspace, title, description, state, assignee, version, created_at, updated_at, completed_at`

// Task returns one task.
func (s *Store) Task(ctx context.Context, id domain.TaskID) (domain.Task, error) {
	tasks, err := s.query(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id)
	if err != nil {
		return domain.Task{}, err
	}
	if len(tasks) == 0 {
		return domain.Task{}, fmt.Errorf("%s: %w", id, app.ErrNotFound)
	}
	return tasks[0], nil
}

// Tasks returns tasks matching f in ID order.
func (s *Store) Tasks(ctx context.Context, f app.TaskFilter) ([]domain.Task, error) {
	var where []string
	var args []any
	if f.Project != "" {
		where = append(where, "project = ?")
		args = append(args, f.Project)
	}
	if len(f.States) > 0 {
		where = append(where, "state IN (?"+strings.Repeat(", ?", len(f.States)-1)+")")
		for _, st := range f.States {
			args = append(args, st)
		}
	}
	q := `SELECT ` + taskColumns + ` FROM tasks`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	return s.query(ctx, q+" ORDER BY id", args...)
}

func (s *Store) query(ctx context.Context, q string, args ...any) ([]domain.Task, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("read tasks: %w", err)
	}
	defer rows.Close()
	var tasks []domain.Task
	for rows.Next() {
		var t domain.Task
		var created, updated, completed string
		if err := rows.Scan(&t.ID, &t.Project, &t.Workspace, &t.Title, &t.Description, &t.State, &t.Assignee, &t.Version,
			&created, &updated, &completed); err != nil {
			return nil, fmt.Errorf("read tasks: %w", err)
		}
		t.CreatedAt, t.UpdatedAt, t.CompletedAt = decodeTime(created), decodeTime(updated), decodeTime(completed)
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read tasks: %w", err)
	}
	rows.Close()
	for i := range tasks {
		if tasks[i].Criteria, err = s.criteria(ctx, tasks[i].ID); err != nil {
			return nil, err
		}
	}
	return tasks, nil
}

func (s *Store) criteria(ctx context.Context, id domain.TaskID) ([]domain.Criterion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT text, process, checked, checked_at, run_process_id, run_state, run_exit_code, run_detail, run_at
		FROM task_criteria WHERE task_id = ? ORDER BY position`, id)
	if err != nil {
		return nil, fmt.Errorf("read criteria of %s: %w", id, err)
	}
	defer rows.Close()
	var list []domain.Criterion
	for rows.Next() {
		var c domain.Criterion
		var checkedAt, runPID, runState, runDetail, runAt string
		var exitCode sql.NullInt64
		if err := rows.Scan(&c.Text, &c.Process, &c.Checked, &checkedAt, &runPID, &runState, &exitCode, &runDetail, &runAt); err != nil {
			return nil, fmt.Errorf("read criteria of %s: %w", id, err)
		}
		c.CheckedAt = decodeTime(checkedAt)
		if runState != "" {
			r := &domain.CriterionRun{ProcessID: domain.ProcessID(runPID), State: domain.ProcessState(runState), Detail: runDetail, At: decodeTime(runAt)}
			if exitCode.Valid {
				code := int(exitCode.Int64)
				r.ExitCode = &code
			}
			c.LastRun = r
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// TaskEvents returns a task's history, oldest first.
func (s *Store) TaskEvents(ctx context.Context, id domain.TaskID) ([]domain.TaskEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, kind, from_state, to_state, note FROM task_events WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("read history of %s: %w", id, err)
	}
	defer rows.Close()
	var events []domain.TaskEvent
	for rows.Next() {
		ev := domain.TaskEvent{TaskID: id}
		var at string
		if err := rows.Scan(&at, &ev.Kind, &ev.From, &ev.To, &ev.Note); err != nil {
			return nil, fmt.Errorf("read history of %s: %w", id, err)
		}
		ev.At = decodeTime(at)
		events = append(events, ev)
	}
	return events, rows.Err()
}

// SaveAgentSession inserts or updates a session record.
func (s *Store) SaveAgentSession(ctx context.Context, r domain.AgentSessionRecord) error {
	var task any
	if r.TaskID != 0 {
		task = r.TaskID
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_sessions (provider_session_id, agent_id, provider, project, workspace, agent, task_id, started_at, finished_at, state)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (provider_session_id) DO UPDATE SET finished_at = excluded.finished_at, state = excluded.state`,
		r.ProviderSessionID, r.AgentID, r.Provider, r.Project, r.Workspace, r.Agent, task,
		encodeTime(r.StartedAt), encodeTime(r.FinishedAt), r.State)
	if err != nil {
		return fmt.Errorf("record agent session: %w", err)
	}
	return nil
}

// AgentSessions returns the sessions started for a task, oldest first.
func (s *Store) AgentSessions(ctx context.Context, id domain.TaskID) ([]domain.AgentSessionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider_session_id, agent_id, provider, project, workspace, agent, started_at, finished_at, state
		FROM agent_sessions WHERE task_id = ? ORDER BY started_at`, id)
	if err != nil {
		return nil, fmt.Errorf("read agent sessions: %w", err)
	}
	defer rows.Close()
	var list []domain.AgentSessionRecord
	for rows.Next() {
		r := domain.AgentSessionRecord{TaskID: id}
		var started, finished string
		if err := rows.Scan(&r.ProviderSessionID, &r.AgentID, &r.Provider, &r.Project, &r.Workspace, &r.Agent, &started, &finished, &r.State); err != nil {
			return nil, fmt.Errorf("read agent sessions: %w", err)
		}
		r.StartedAt, r.FinishedAt = decodeTime(started), decodeTime(finished)
		list = append(list, r)
	}
	return list, rows.Err()
}

// SaveWorktree inserts or replaces a task's worktree record and appends
// events, in one transaction.
func (s *Store) SaveWorktree(ctx context.Context, w domain.Worktree, events ...domain.TaskEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO worktrees (task_id, project, repo, path, project_dir, branch, base_ref, base_commit, state, created_at, removed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (task_id) DO UPDATE SET project = excluded.project, repo = excluded.repo, path = excluded.path,
			project_dir = excluded.project_dir, branch = excluded.branch, base_ref = excluded.base_ref,
			base_commit = excluded.base_commit, state = excluded.state, created_at = excluded.created_at, removed_at = excluded.removed_at`,
		w.TaskID, w.Project, w.Repo, w.Path, w.ProjectDir, w.Branch, w.BaseRef, w.BaseCommit, w.State,
		encodeTime(w.CreatedAt), encodeTime(w.RemovedAt)); err != nil {
		return fmt.Errorf("save worktree of %s: %w", w.TaskID, err)
	}
	if err := writeEvents(ctx, tx, events...); err != nil {
		return err
	}
	return tx.Commit()
}

// Worktree returns a task's latest worktree record.
func (s *Store) Worktree(ctx context.Context, id domain.TaskID) (domain.Worktree, error) {
	w := domain.Worktree{TaskID: id}
	var created, removed string
	err := s.db.QueryRowContext(ctx, `SELECT project, repo, path, project_dir, branch, base_ref, base_commit, state, created_at, removed_at
		FROM worktrees WHERE task_id = ?`, id).Scan(&w.Project, &w.Repo, &w.Path, &w.ProjectDir, &w.Branch, &w.BaseRef, &w.BaseCommit, &w.State, &created, &removed)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Worktree{}, fmt.Errorf("worktree of %s: %w", id, app.ErrNotFound)
	}
	if err != nil {
		return domain.Worktree{}, fmt.Errorf("read worktree of %s: %w", id, err)
	}
	w.CreatedAt, w.RemovedAt = decodeTime(created), decodeTime(removed)
	return w, nil
}

// Dependencies returns every task dependency.
func (s *Store) Dependencies(ctx context.Context) (domain.Dependencies, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, depends_on FROM task_dependencies ORDER BY task_id, depends_on`)
	if err != nil {
		return nil, fmt.Errorf("read dependencies: %w", err)
	}
	defer rows.Close()
	deps := domain.Dependencies{}
	for rows.Next() {
		var task, on domain.TaskID
		if err := rows.Scan(&task, &on); err != nil {
			return nil, fmt.Errorf("read dependencies: %w", err)
		}
		deps[task] = append(deps[task], on)
	}
	return deps, rows.Err()
}

// SetDependency adds (or with add=false removes) "task depends on on" and
// appends events, in one transaction. Adding refuses an edge that would make
// a cycle; the check reads the dependencies inside the same transaction.
func (s *Store) SetDependency(ctx context.Context, task, on domain.TaskID, add bool, events ...domain.TaskEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if add {
		rows, err := tx.QueryContext(ctx, `SELECT task_id, depends_on FROM task_dependencies`)
		if err != nil {
			return err
		}
		deps := domain.Dependencies{}
		for rows.Next() {
			var a, b domain.TaskID
			if err := rows.Scan(&a, &b); err != nil {
				rows.Close()
				return err
			}
			deps[a] = append(deps[a], b)
		}
		rows.Close()
		if deps.WouldCycle(task, on) {
			return fmt.Errorf("%s cannot depend on %s: %w", task, on, app.ErrDependencyCycle)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO task_dependencies (task_id, depends_on) VALUES (?, ?)`, task, on); err != nil {
			return fmt.Errorf("add dependency: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM task_dependencies WHERE task_id = ? AND depends_on = ?`, task, on); err != nil {
		return fmt.Errorf("remove dependency: %w", err)
	}
	if err := writeEvents(ctx, tx, events...); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteTask removes a task, its criteria, history, worktree records, and
// its own dependencies (by cascade), unless it changed or something refers
// to it; the checks run in the same statement as the delete.
func (s *Store) DeleteTask(ctx context.Context, id domain.TaskID, version int) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM tasks WHERE id = ? AND version = ?
		AND NOT EXISTS (SELECT 1 FROM agent_sessions WHERE task_id = ?)
		AND NOT EXISTS (SELECT 1 FROM worktrees WHERE task_id = ?)
		AND NOT EXISTS (SELECT 1 FROM task_dependencies WHERE depends_on = ?)`, id, version, id, id, id)
	if err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		if _, err := s.Task(ctx, id); err != nil {
			return err
		}
		return fmt.Errorf("%s: %w", id, app.ErrConflict)
	}
	return nil
}

// Layouts returns every workspace's layout document.
func (s *Store) Layouts(ctx context.Context) ([]app.Layout, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project, workspace, document FROM ui_layouts`)
	if err != nil {
		return nil, fmt.Errorf("read layouts: %w", err)
	}
	defer rows.Close()
	var list []app.Layout
	for rows.Next() {
		var l app.Layout
		if err := rows.Scan(&l.Project, &l.Workspace, &l.Document); err != nil {
			return nil, fmt.Errorf("read layouts: %w", err)
		}
		list = append(list, l)
	}
	return list, rows.Err()
}

// SaveLayout inserts or replaces a workspace's layout document, unless a
// newer change is saved already (two TUIs, or a save that was still going on
// when the TUI quit).
func (s *Store) SaveLayout(ctx context.Context, l app.Layout) error {
	at := l.ChangedAt
	if at.IsZero() {
		at = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO ui_layouts (project, workspace, document, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (project, workspace) DO UPDATE SET document = excluded.document, updated_at = excluded.updated_at
		WHERE excluded.updated_at >= ui_layouts.updated_at`,
		l.Project, l.Workspace, l.Document, at.UnixNano())
	if err != nil {
		return fmt.Errorf("save layout: %w", err)
	}
	return nil
}

// DeleteLayouts removes a workspace's layout, or every one of a project's
// when workspace is empty.
func (s *Store) DeleteLayouts(ctx context.Context, project, workspace string) error {
	q, args := `DELETE FROM ui_layouts WHERE project = ?`, []any{project}
	if workspace != "" {
		q, args = q+` AND workspace = ?`, append(args, workspace)
	}
	if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("delete layouts: %w", err)
	}
	return nil
}

// RenameLayouts moves a project's layouts to its new name.
func (s *Store) RenameLayouts(ctx context.Context, from, to string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE ui_layouts SET project = ? WHERE project = ?`, to, from); err != nil {
		return fmt.Errorf("rename layouts: %w", err)
	}
	return nil
}
