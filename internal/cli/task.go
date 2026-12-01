package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/daemon"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/git"
	"github.com/syahronihermawan/londok/internal/storage/sqlite"
)

// DatabaseFile is the task database's name inside the data directory.
const DatabaseFile = "londok.db"

// taskEnv is what task commands need: configuration, the store, and the
// service over them. close must be called when done.
type taskEnv struct {
	cfg   *config.Config
	store *sqlite.Store
	svc   *app.TaskService
	ws    *daemon.Client
}

// openTasks opens the task database. With withRuntime, it also starts a
// supervisor so criteria can run.
func (a *program) openTasks(ctx context.Context, withRuntime bool) (*taskEnv, error) {
	cfg, err := a.loadConfig()
	if err != nil {
		return nil, err
	}
	dataDir, err := config.DataDir(a.getenv, a.homeDir)
	if err != nil {
		return nil, err
	}
	store, err := sqlite.Open(ctx, filepath.Join(dataDir, DatabaseFile))
	if err != nil {
		return nil, err
	}
	env := &taskEnv{cfg: cfg, store: store}
	if withRuntime {
		if env.ws, err = a.connect(ctx, cfg.Path); err != nil {
			store.Close()
			return nil, err
		}
	}
	var rt app.Runtime // a nil *daemon.Client must not become a non-nil interface
	if env.ws != nil {
		rt = env.ws
	}
	env.svc = app.NewTaskService(store, cfg.Projects, rt, app.TaskOptions{Git: git.Git{}})
	return env, nil
}

func (e *taskEnv) close(ctx context.Context) error {
	var err error
	if e.ws != nil {
		err = e.ws.Close() // what it started was stopped, or ended
	}
	return errors.Join(err, e.store.Close())
}

// withTasks runs f with an open task environment and closes it afterwards.
func (a *program) withTasks(cmd *cobra.Command, withRuntime bool, f func(*taskEnv) error) error {
	env, err := a.openTasks(cmd.Context(), withRuntime)
	if err != nil {
		return err
	}
	return errors.Join(f(env), env.close(cmd.Context()))
}

func parseTaskArg(s string) (domain.TaskID, error) {
	id, err := domain.ParseTaskID(s)
	if err != nil {
		return 0, usageError{err}
	}
	return id, nil
}

// criterionFlags collects --criterion and --verify values.
type criterionFlags struct {
	checks  []string
	verifys []string
}

func (c *criterionFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&c.checks, "criterion", nil, "criterion you check yourself (repeatable)")
	cmd.Flags().StringArrayVar(&c.verifys, "verify", nil, `criterion verified by running a workspace process, as "process=text" (repeatable)`)
}

func (c *criterionFlags) criteria() ([]domain.Criterion, error) {
	var list []domain.Criterion
	for _, text := range c.checks {
		list = append(list, domain.Criterion{Text: text})
	}
	for _, v := range c.verifys {
		process, text, ok := strings.Cut(v, "=")
		if !ok || process == "" || text == "" {
			return nil, usageError{fmt.Errorf(`invalid --verify %q (expected "process=text")`, v)}
		}
		list = append(list, domain.Criterion{Text: text, Process: process})
	}
	return list, nil
}

func readDescription(flagValue, file string, stdin io.Reader) (string, bool, error) {
	switch {
	case flagValue != "" && file != "":
		return "", false, usageError{errors.New("use --description or --description-file, not both")}
	case file == "-":
		b, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		return string(b), true, err
	case file != "":
		b, err := os.ReadFile(file)
		return string(b), true, err
	}
	return flagValue, flagValue != "", nil
}

func (a *program) newTaskCommand() *cobra.Command {
	var (
		workspace, description, descriptionFile string
		crit                                    criterionFlags
	)
	add := &cobra.Command{
		Use:   "add <project> <title>",
		Short: "Create a task",
		Long: `Create a task. An agent working on it receives the title and the description
as its prompt: say the goal, the limits (what not to change or run), and what
you expect back.

Criteria are conditions for done, checked after reviewing the work: a
--criterion is one you check yourself (londok task check), not a question for
the agent; a --verify "process=text" is checked by running a workspace
process, and passes when it exits 0.`,
		Example: `  londok task add shop "Fix the cart total" --workspace dev \
    --description "Rounding is off for discounts. Change only cart/; do not run migrations." \
    --criterion "Reviewed the diff" --verify "test=Tests pass"`,
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			desc, _, err := readDescription(description, descriptionFile, cmd.InOrStdin())
			if err != nil {
				return err
			}
			criteria, err := crit.criteria()
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				t, err := e.svc.AddTask(cmd.Context(), app.NewTask{Project: args[0], Workspace: workspace, Title: args[1], Description: desc, Criteria: criteria})
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "created %s: %s\n", t.ID, t.Title)
				return nil
			})
		},
	}
	add.Flags().StringVar(&workspace, "workspace", "", "workspace the task belongs to (needed for --verify and agents)")
	add.Flags().StringVar(&description, "description", "", "task description")
	add.Flags().StringVar(&descriptionFile, "description-file", "", `read the description from a file ("-" for stdin)`)
	crit.register(add)

	var all bool
	var states []string
	list := &cobra.Command{
		Use:   "list [project]",
		Short: "List open tasks (or all with --all)",
		Args:  usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			f := app.TaskFilter{}
			if len(args) == 1 {
				f.Project = args[0]
			}
			for _, st := range states {
				f.States = append(f.States, domain.TaskState(st))
			}
			if len(f.States) == 0 && !all {
				f.States = []domain.TaskState{domain.TaskPending, domain.TaskAssigned, domain.TaskInProgress, domain.TaskBlocked}
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				tasks, err := e.svc.Tasks(cmd.Context(), f)
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if len(tasks) == 0 {
					fmt.Fprintln(out, "No tasks.")
					return nil
				}
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tSTATE\tPROJECT\tASSIGNEE\tCRITERIA\tTITLE")
				for _, t := range tasks {
					project := t.Project
					if !e.svc.ProjectKnown(t.Project) {
						project += " (not configured)"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.State, project, orDash(t.Assignee), criteriaSummary(t), t.Title)
				}
				return tw.Flush()
			})
		},
	}
	list.Flags().BoolVar(&all, "all", false, "include completed, failed, and cancelled tasks")
	list.Flags().StringSliceVar(&states, "state", nil, "only tasks in these states")

	show := &cobra.Command{
		Use:   "show <task>",
		Short: "Show a task with its criteria, history, and agent sessions",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				return printTask(cmd.Context(), cmd.OutOrStdout(), e.svc, id)
			})
		},
	}

	var title string
	var editCrit criterionFlags
	edit := &cobra.Command{
		Use:   "edit <task>",
		Short: "Change a task's title or description, or add criteria",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			var e app.TaskEdit
			if cmd.Flags().Changed("title") {
				e.Title = &title
			}
			desc, changed, err := readDescription(description, descriptionFile, cmd.InOrStdin())
			if err != nil {
				return err
			}
			if changed || cmd.Flags().Changed("description") {
				e.Description = &desc
			}
			if e.AddCriteria, err = editCrit.criteria(); err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(env *taskEnv) error {
				t, err := env.svc.EditTask(cmd.Context(), id, e)
				if err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "updated %s\n", t.ID)
				}
				return err
			})
		},
	}
	edit.Flags().StringVar(&title, "title", "", "new title")
	edit.Flags().StringVar(&description, "description", "", "new description")
	edit.Flags().StringVar(&descriptionFile, "description-file", "", `read the new description from a file ("-" for stdin)`)
	editCrit.register(edit)

	var unassign bool
	assign := &cobra.Command{
		Use:   "assign <task> <workspace/agent>",
		Short: "Assign a task to an agent (or --none)",
		Args: usageArgs(func(cmd *cobra.Command, args []string) error {
			if unassign {
				return cobra.ExactArgs(1)(cmd, args)
			}
			return cobra.ExactArgs(2)(cmd, args)
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			assignee := ""
			if !unassign {
				assignee = args[1]
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				t, err := e.svc.Assign(cmd.Context(), id, assignee)
				if err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%s: assignee %s, state %s\n", t.ID, orDash(t.Assignee), t.State)
				}
				return err
			})
		},
	}
	assign.Flags().BoolVar(&unassign, "none", false, "remove the assignee")

	cmds := []*cobra.Command{add, list, show, edit, assign}
	for _, sc := range []struct {
		use, short string
		to         domain.TaskState
	}{
		{"start", "Mark a task in progress", domain.TaskInProgress},
		{"reopen", "Reopen a completed or failed task", domain.TaskInProgress},
		{"block", "Mark a task blocked", domain.TaskBlocked},
		{"fail", "Mark a task failed", domain.TaskFailed},
		{"cancel", "Cancel a task", domain.TaskCancelled},
	} {
		cmds = append(cmds, a.newTaskStateCommand(sc.use, sc.short, sc.to))
	}

	var note string
	var force bool
	done := &cobra.Command{
		Use:   "done <task>",
		Short: "Mark a task completed after review",
		Long: `Mark a task completed after you have reviewed the work.

Every criterion must be checked or passed by its latest run; otherwise the
command refuses and lists the unmet criteria. Use --force to complete anyway;
the history records that criteria were unmet.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				t, err := e.svc.Complete(cmd.Context(), id, note, force)
				if err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%s completed\n", t.ID)
				}
				return err
			})
		},
	}
	done.Flags().StringVar(&note, "note", "", "note for the history")
	done.Flags().BoolVar(&force, "force", false, "complete even if criteria are unmet")

	cmds = append(cmds, done,
		a.newCriterionCommand("check", "Check a criterion", true),
		a.newCriterionCommand("uncheck", "Uncheck a criterion", false),
	)

	verify := &cobra.Command{
		Use:   "verify <task> [criterion]",
		Short: "Run the processes of a task's criteria and record the results",
		Long: `Run the processes of a task's criteria (all of them, or one) and record
the results as evidence. Results never complete the task by themselves.`,
		Args: usageArgs(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			only := 0
			if len(args) == 2 {
				if only, err = strconv.Atoi(args[1]); err != nil {
					return usageError{fmt.Errorf("invalid criterion %q", args[1])}
				}
			}
			return a.withTasks(cmd, true, func(e *taskEnv) error {
				return verifyTask(cmd.Context(), cmd.OutOrStdout(), e.svc, id, only)
			})
		},
	}

	prompt := &cobra.Command{
		Use:   "prompt <task>",
		Short: "Print the prompt an agent receives when it works on the task",
		Long: `Print the prompt an agent receives when it works on the task.

To start the assigned agent with this prompt, select the task in the TUI and
press w: agent sessions live only as long as the Londok process that started
them, so they are started from the TUI.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				t, err := e.svc.Task(cmd.Context(), id)
				if err == nil {
					fmt.Fprintln(cmd.OutOrStdout(), app.WorkPrompt(t))
				}
				return err
			})
		},
	}

	export := &cobra.Command{
		Use:   "export",
		Short: "Write all tasks with their history and agent sessions as JSON",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				return exportTasks(cmd.Context(), cmd.OutOrStdout(), e.svc)
			})
		},
	}
	var yes bool
	del := &cobra.Command{
		Use:   "delete <task> [--yes]",
		Short: "Delete a task created by mistake",
		Long: `Delete a task created by mistake, with its criteria and history. Only a task
that nothing refers to can be deleted: no agent worked on it, it never had a
worktree, no task depends on it, and it is not in progress. Cancel other tasks
instead, which keeps their history. You are asked to confirm; scripts pass
--yes.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				t, err := e.svc.Task(cmd.Context(), id)
				if err != nil {
					return err
				}
				if !yes {
					ok, err := confirmPrompt(cmd.ErrOrStderr(), fmt.Sprintf("Delete %s %q? It cannot be undone.", id, t.Title))
					switch {
					case errors.Is(err, errNotInteractive):
						return errors.New("deleting a task cannot be undone; pass --yes to confirm")
					case err != nil:
						return err
					case !ok:
						return errors.New("not deleted")
					}
				}
				if err := e.svc.Delete(cmd.Context(), id); err != nil {
					return err
				}
				a.done(cmd, "Deleted %s.", id)
				return nil
			})
		},
	}
	del.Flags().BoolVar(&yes, "yes", false, "delete without asking")
	cmds = append(cmds, verify, prompt, export, del, a.newWorktreeCommand(), a.newReviewCommand(), a.newWorkCommand(),
		a.newDependCommand("depend", "Make a task wait for others to be completed", true),
		a.newDependCommand("undepend", "Remove dependencies", false),
		a.newGraphCommand())
	return newGroupCommand("task", "Create, track, and review tasks", cmds...)
}

func (a *program) newTaskStateCommand(use, short string, to domain.TaskState) *cobra.Command {
	var note string
	cmd := &cobra.Command{
		Use:   use + " <task>",
		Short: short,
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				t, err := e.svc.SetState(cmd.Context(), id, to, note)
				if err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%s is now %s\n", t.ID, t.State)
				}
				return err
			})
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "note for the history")
	return cmd
}

func (a *program) newCriterionCommand(use, short string, checked bool) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <task> <criterion>",
		Short: short,
		Args:  usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(args[1])
			if err != nil {
				return usageError{fmt.Errorf("invalid criterion %q", args[1])}
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				t, err := e.svc.SetCriterion(cmd.Context(), id, n, checked)
				if err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%s criteria: %s\n", t.ID, criteriaSummary(t))
				}
				return err
			})
		},
	}
}

func verifyTask(ctx context.Context, out io.Writer, svc *app.TaskService, id domain.TaskID, only int) error {
	t, err := svc.Task(ctx, id)
	if err != nil {
		return err
	}
	ran, failed := 0, 0
	for i, c := range t.Criteria {
		n := i + 1
		if c.Process == "" || (only != 0 && only != n) {
			continue
		}
		fmt.Fprintf(out, "%d. %s: running %s…\n", n, c.Text, c.Process)
		run, err := svc.VerifyCriterion(ctx, id, n)
		if err != nil {
			return err
		}
		ran++
		verdict := "passed"
		if !run.Passed() {
			verdict, failed = "FAILED", failed+1
		}
		fmt.Fprintf(out, "   %s (%s)\n", verdict, run.Detail)
	}
	switch {
	case only != 0 && ran == 0:
		return fmt.Errorf("%s has no criterion %d with a process to run", id, only)
	case ran == 0:
		fmt.Fprintf(out, "%s has no criteria with processes to run.\n", id)
	case failed > 0:
		return fmt.Errorf("%d of %d criteria failed", failed, ran)
	}
	return nil
}

func printTask(ctx context.Context, w io.Writer, svc *app.TaskService, id domain.TaskID) error {
	t, err := svc.Task(ctx, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s  %s\n", t.ID, t.Title)
	fmt.Fprintf(w, "State:     %s\n", t.State)
	project := t.Project
	if !svc.ProjectKnown(t.Project) {
		project += " (not in the current configuration)"
	}
	fmt.Fprintf(w, "Project:   %s\n", project)
	fmt.Fprintf(w, "Workspace: %s\n", orDash(t.Workspace))
	fmt.Fprintf(w, "Assignee:  %s\n", orDash(t.Assignee))
	fmt.Fprintf(w, "Created:   %s\n", formatTime(t.CreatedAt))
	if !t.CompletedAt.IsZero() {
		fmt.Fprintf(w, "Completed: %s\n", formatTime(t.CompletedAt))
	}
	if deps, err := svc.Dependencies(ctx); err != nil {
		return err
	} else if len(deps[id]) > 0 {
		names := make([]string, len(deps[id]))
		for i, d := range deps[id] {
			names[i] = d.String()
		}
		fmt.Fprintf(w, "Depends on: %s\n", strings.Join(names, ", "))
	}
	if wt, active, err := svc.ActiveWorktree(ctx, id); err != nil {
		return err
	} else if active {
		fmt.Fprintf(w, "Worktree:  %s (branch %s)\n", wt.Path, wt.Branch)
	}
	if d := strings.TrimSpace(t.Description); d != "" {
		fmt.Fprintf(w, "\n%s\n", d)
	}
	if len(t.Criteria) > 0 {
		fmt.Fprintln(w, "\nCriteria:")
		for i, c := range t.Criteria {
			fmt.Fprintf(w, "  %d. %s %s\n", i+1, criterionMark(c), criterionText(c))
		}
	}
	events, err := svc.History(ctx, id)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "\nHistory:")
	for _, ev := range events {
		fmt.Fprintf(w, "  %s  %s\n", formatTime(ev.At), describeEvent(ev))
	}
	sessions, err := svc.Sessions(ctx, id)
	if err != nil {
		return err
	}
	if len(sessions) > 0 {
		fmt.Fprintln(w, "\nAgent sessions:")
		for _, s := range sessions {
			fmt.Fprintf(w, "  %s  %s  %s (session %s)\n", formatTime(s.StartedAt), s.AgentID, s.State, s.ProviderSessionID)
		}
	}
	return nil
}

// criterionMark is [x] when checked, [✓]/[✗] for the latest run, [ ] otherwise.
func criterionMark(c domain.Criterion) string {
	switch {
	case c.Checked:
		return "[x]"
	case c.LastRun.Passed():
		return "[✓]"
	case c.LastRun != nil:
		return "[✗]"
	}
	return "[ ]"
}

func criterionText(c domain.Criterion) string {
	if c.Process == "" {
		return c.Text
	}
	s := fmt.Sprintf("%s (runs %s", c.Text, c.Process)
	if c.LastRun != nil {
		s += fmt.Sprintf("; last run %s: %s", formatTime(c.LastRun.At), c.LastRun.Detail)
	}
	return s + ")"
}

func describeEvent(ev domain.TaskEvent) string {
	s := string(ev.Kind)
	if ev.Kind == domain.TaskEventStateChanged {
		s = fmt.Sprintf("%s → %s", ev.From, ev.To)
	}
	if ev.Kind == domain.TaskEventCreated {
		s = "created"
	}
	if ev.Note != "" && ev.Kind != domain.TaskEventCreated {
		s += ": " + ev.Note
	}
	return s
}

func criteriaSummary(t domain.Task) string {
	if len(t.Criteria) == 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d", len(t.Criteria)-len(t.UnmetCriteria()), len(t.Criteria))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// exportTasks writes every task with its history and sessions as JSON.
func exportTasks(ctx context.Context, w io.Writer, svc *app.TaskService) error {
	tasks, err := svc.Tasks(ctx, app.TaskFilter{})
	if err != nil {
		return err
	}
	// Field names follow the Go types, so the export mirrors the data model.
	type exported struct {
		domain.Task
		History       []domain.TaskEvent
		AgentSessions []domain.AgentSessionRecord
	}
	out := struct {
		ExportedAt time.Time
		Tasks      []exported
	}{ExportedAt: time.Now().UTC(), Tasks: []exported{}}
	for _, t := range tasks {
		history, err := svc.History(ctx, t.ID)
		if err != nil {
			return err
		}
		sessions, err := svc.Sessions(ctx, t.ID)
		if err != nil {
			return err
		}
		out.Tasks = append(out.Tasks, exported{Task: t, History: history, AgentSessions: sessions})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func (a *program) newWorktreeCommand() *cobra.Command {
	var base string
	add := &cobra.Command{
		Use:   "add <task>",
		Short: "Create an isolated Git worktree and branch for a task",
		Long: `Create an isolated Git worktree for a task, next to the project's repository
in <repo>.worktrees/, on a new branch londok/T<n>-<title>. The branch starts
from the branch checked out in the repository unless --base is given; if it
exists from an earlier worktree, it is checked out again.

Once a task has a worktree, its criteria run and its agent works there.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				w, err := e.svc.CreateWorktree(cmd.Context(), id, base)
				if err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "created worktree for %s\n  path:   %s\n  branch: %s (from %s)\n", id, w.Path, w.Branch, w.BaseRef)
				}
				return err
			})
		},
	}
	add.Flags().StringVar(&base, "base", "", "branch or commit to start from (default: the checked-out branch)")

	var force, deleteBranch bool
	remove := &cobra.Command{
		Use:   "remove <task>",
		Short: "Remove a task's worktree (its branch is kept)",
		Long: `Remove a task's worktree. A worktree with uncommitted or untracked changes is
not removed unless --force is given, which discards those changes. The branch
is kept; --delete-branch deletes it only if it is fully merged.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				w, err := e.svc.RemoveWorktree(cmd.Context(), id, force, deleteBranch)
				var dirty *app.DirtyWorktreeError
				if errors.As(err, &dirty) {
					fmt.Fprintln(cmd.ErrOrStderr(), "Uncommitted or untracked changes:")
					for _, c := range dirty.Changes {
						fmt.Fprintf(cmd.ErrOrStderr(), "  %s %s\n", c.Code, c.Path)
					}
				}
				if w.State == domain.WorktreeRemoved {
					fmt.Fprintf(cmd.OutOrStdout(), "removed the worktree of %s (branch %s kept unless deleted)\n", id, w.Branch)
				}
				return err
			})
		},
	}
	remove.Flags().BoolVar(&force, "force", false, "remove even with uncommitted changes, discarding them")
	remove.Flags().BoolVar(&deleteBranch, "delete-branch", false, "also delete the branch if it is fully merged")
	return newGroupCommand("worktree", "Manage a task's Git worktree", add, remove)
}

func (a *program) newReviewCommand() *cobra.Command {
	var diff bool
	cmd := &cobra.Command{
		Use:   "review <task> [--diff]",
		Short: "Summarize a task's worktree changes for review",
		Long: `Summarize a task's worktree: uncommitted changes, commits on its branch, and
the diff since it was created. With --diff, print the whole diff after it:
what the branch committed, then what is not committed yet. Londok never
merges; it prints the commands to merge the branch yourself after reviewing
it.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				r, err := e.svc.Review(cmd.Context(), id)
				if err != nil {
					return err
				}
				printReview(cmd.OutOrStdout(), r)
				if !diff {
					return nil
				}
				d, err := e.svc.Diff(cmd.Context(), id)
				if err != nil {
					return err
				}
				printDiff(cmd.OutOrStdout(), d)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&diff, "diff", false, "print the whole diff too")
	return cmd
}

func printDiff(w io.Writer, d app.WorktreeDiff) {
	fmt.Fprintf(w, "\n=== Committed on %s\n", d.Worktree.Branch)
	fmt.Fprint(w, orNothing(d.Committed))
	if d.Worktree.State == domain.WorktreeActive && !d.Missing {
		fmt.Fprintf(w, "\n=== Not committed yet\n")
		fmt.Fprint(w, orNothing(d.Uncommitted))
		for _, f := range d.Untracked {
			fmt.Fprintf(w, "new file, not added: %s\n", f)
		}
	}
	if d.Truncated {
		fmt.Fprintln(w, "\n(the diff is longer than shown; see it whole with git in the worktree)")
	}
}

func orNothing(patch string) string {
	if strings.TrimSpace(patch) == "" {
		return "nothing\n"
	}
	return strings.TrimRight(patch, "\n") + "\n"
}

func printReview(w io.Writer, r app.WorktreeReview) {
	wt := r.Worktree
	fmt.Fprintf(w, "%s  branch %s (from %s, %.12s)\n", wt.TaskID, wt.Branch, wt.BaseRef, wt.BaseCommit)
	switch {
	case wt.State == domain.WorktreeRemoved:
		fmt.Fprintf(w, "Worktree removed %s; the branch remains.\n", formatTime(wt.RemovedAt))
	case r.Missing:
		fmt.Fprintf(w, "Worktree directory %s is missing; run londok task worktree remove %s to clean up.\n", wt.Path, wt.TaskID)
	default:
		fmt.Fprintf(w, "Worktree: %s\n", wt.Path)
	}
	if len(r.Changes) > 0 {
		fmt.Fprintf(w, "\nUncommitted changes (%d) — commit them in the worktree before merging:\n", len(r.Changes))
		for _, c := range r.Changes {
			fmt.Fprintf(w, "  %s %s\n", c.Code, c.Path)
		}
	}
	fmt.Fprintf(w, "\nCommits on the branch: %d\n", r.CommitsAhead)
	if r.DiffStat != "" {
		fmt.Fprintf(w, "%s\n", r.DiffStat)
	}
	if len(r.MergeCommands) > 0 {
		fmt.Fprintln(w, "\nAfter reviewing, merge it yourself with:")
		for _, c := range r.MergeCommands {
			fmt.Fprintf(w, "  %s\n", c)
		}
	}
}

func (a *program) newDependCommand(use, short string, add bool) *cobra.Command {
	var on []string
	cmd := &cobra.Command{
		Use:   use + " <task> --on <task>[,<task>...]",
		Short: short,
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			if len(on) == 0 {
				return usageError{errors.New("--on is required")}
			}
			var others []domain.TaskID
			for _, s := range on {
				other, err := parseTaskArg(s)
				if err != nil {
					return err
				}
				others = append(others, other)
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				for _, other := range others {
					var err error
					if add {
						err = e.svc.Depend(cmd.Context(), id, other)
					} else {
						err = e.svc.Undepend(cmd.Context(), id, other)
					}
					if err != nil {
						return err
					}
				}
				deps, err := e.svc.Dependencies(cmd.Context())
				if err != nil {
					return err
				}
				names := []string{}
				for _, d := range deps[id] {
					names = append(names, d.String())
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s depends on: %s\n", id, orDash(strings.Join(names, ", ")))
				return nil
			})
		},
	}
	cmd.Flags().StringSliceVar(&on, "on", nil, "tasks it depends on")
	return cmd
}

func (a *program) newGraphCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "graph",
		Short: "Show open tasks in dependency order and whether each can start",
		Long: `Show open tasks in dependency order, with whether a multi-agent run would
start each one and why not. Agent sessions are known only inside a running
TUI, so running sessions are not shown here.`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				plan, err := app.NewOrchestrator(e.svc, nil, e.cfg.Orchestration.MaxAgents).Plan(cmd.Context())
				if err != nil {
					return err
				}
				deps, err := e.svc.Dependencies(cmd.Context())
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if len(plan.Items) == 0 {
					fmt.Fprintln(out, "No open tasks.")
					return nil
				}
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tSTATUS\tDEPENDS ON\tTITLE\tDETAIL")
				for _, it := range plan.Items {
					var on []string
					for _, d := range deps[it.Task.ID] {
						on = append(on, d.String())
					}
					detail := it.Reason
					for _, w := range it.Warnings {
						detail = strings.TrimPrefix(detail+"; warning: "+w, "; ")
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Task.ID, it.Readiness, orDash(strings.Join(on, ",")), it.Task.Title, detail)
				}
				if err := tw.Flush(); err != nil {
					return err
				}
				fmt.Fprintf(out, "\n%d ready, %d waiting, %d blocked; a run starts at most %d agents at a time (orchestration.max_agents).\n",
					plan.Count(domain.ReadyToStart), plan.Count(domain.ReadyWaiting), plan.Count(domain.ReadyBlocked), plan.Max)
				return nil
			})
		},
	}
}

func (a *program) newWorkCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "work <task>",
		Short: "Run a task's headless agent in the foreground",
		Long: `Run a task's headless agent on the task, in the foreground: the agent gets the
task as its prompt, works without a terminal with only the permissions its
configuration grants, and stops when done. Its criteria are then verified, and
the work waits for your review. Ctrl-C stops the agent.

Interactive agents need you to answer them, so they are started from the TUI
(select the task in the Tasks view and press w).`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseTaskArg(args[0])
			if err != nil {
				return err
			}
			return a.withTasks(cmd, true, func(e *taskEnv) error {
				return runHeadless(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), e, id)
			})
		},
	}
}

func runHeadless(ctx context.Context, out, errOut io.Writer, e *taskEnv, id domain.TaskID) error {
	def, err := e.svc.AssignedAgent(ctx, id)
	if err != nil {
		return err
	}
	if def.Mode != domain.ModeHeadless {
		return fmt.Errorf("%s's agent %s is interactive: start it from the TUI (Tasks view, w)", id, def.Name)
	}
	sub := e.ws.Subscribe(4096)
	defer sub.Close()
	aid, err := e.svc.Work(ctx, id, domain.TerminalSize{})
	if err != nil {
		return err
	}
	pid := domain.ProcessID(aid)
	budget := "no budget limit"
	if def.MaxBudgetUSD > 0 {
		budget = fmt.Sprintf("budget $%g", def.MaxBudgetUSD)
	}
	fmt.Fprintf(errOut, "londok: %s is working on %s (headless, permission mode %s, %s); Ctrl-C stops it\n", aid, id, def.PermissionMode, budget)

	interrupted := false
	for done := false; !done; {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				done = true
				break
			}
			switch {
			case ev.Type == domain.EventOutput && ev.ID == pid:
				fmt.Fprintln(out, outputText(out, ev.Line.Text))
			case ev.Type == domain.EventState && ev.ID == pid && ev.Status.State.Terminal():
				done = true
			case ev.Type == domain.EventLagged:
				if st, err := e.ws.Status(pid); err == nil && st.State.Terminal() {
					done = true
				}
			}
		case <-ctx.Done():
			if !interrupted {
				interrupted = true
				fmt.Fprintln(errOut, "\nlondok: stopping the agent")
				_ = e.ws.StopProcess(context.WithoutCancel(ctx), pid, app.StopOptions{})
			}
		}
	}

	agent := waitAgentEnd(e.ws, aid)
	summary := string(agent.State)
	if agent.Detail != "" {
		summary += " (" + agent.Detail + ")"
	}
	fmt.Fprintf(errOut, "londok: agent session %s\n", summary)

	if !interrupted {
		if err := verifyTask(context.WithoutCancel(ctx), errOut, e.svc, id, 0); err != nil {
			fmt.Fprintf(errOut, "londok: %v\n", err)
		}
	}
	fmt.Fprintf(errOut, "londok: review the work with: londok task review %s (or task show %s); complete it with: londok task done %s\n", id, id, id)
	if agent.State != domain.AgentCompleted {
		return errReported
	}
	return nil
}

// waitAgentEnd waits briefly for an agent session to be finalized after its
// process ended: its state is final only once its finish is recorded.
func waitAgentEnd(ws *daemon.Client, id domain.AgentID) domain.AgentStatus {
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, a := range ws.Agents() {
			if a.ID == id && ((a.State.Terminal() && !a.FinishedAt.IsZero()) || time.Now().After(deadline)) {
				return a
			}
		}
		if time.Now().After(deadline) {
			return domain.AgentStatus{ID: id, State: domain.AgentUnknown}
		}
		time.Sleep(50 * time.Millisecond)
	}
}
