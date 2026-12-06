package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/evadcmd/ghzt/internal/workspace"
)

type (
	apiRun struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		DisplayTitle string `json:"display_title"`
		Status       string `json:"status"`
		Conclusion   string `json:"conclusion"`
		Event        string `json:"event"`
		HeadBranch   string `json:"head_branch"`
		HeadSHA      string `json:"head_sha"`
		RunNumber    int    `json:"run_number"`
		RunAttempt   int    `json:"run_attempt"`
		URL          string `json:"html_url"`
		CreatedAt    string `json:"created_at"`
		UpdatedAt    string `json:"updated_at"`
		RunStartedAt string `json:"run_started_at"`
	}
	apiStep struct {
		Name        string `json:"name"`
		Number      int    `json:"number"`
		Status      string `json:"status"`
		Conclusion  string `json:"conclusion"`
		StartedAt   string `json:"started_at"`
		CompletedAt string `json:"completed_at"`
	}
	apiJob struct {
		ID          int64     `json:"id"`
		RunID       int64     `json:"run_id"`
		Name        string    `json:"name"`
		Status      string    `json:"status"`
		Conclusion  string    `json:"conclusion"`
		URL         string    `json:"html_url"`
		StartedAt   string    `json:"started_at"`
		CompletedAt string    `json:"completed_at"`
		Steps       []apiStep `json:"steps"`
	}
)

func newRunCmd(s IO) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run <command>",
		Short: "View GitHub Actions workflow runs",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	cmd.AddCommand(newRunListCmd(s), newRunViewCmd(s))
	return cmd
}

// runListFields are the fields a run has in both commands; view adds jobs,
// which takes a request of its own.
var (
	runListFields = []string{
		"attempt", "conclusion", "createdAt", "databaseId", "displayTitle", "event",
		"headBranch", "headSha", "name", "number", "startedAt", "status", "updatedAt", "url",
	}
	runViewFields = append(slices.Clone(runListFields), "jobs")
)

// runStatuses are the values the API's status filter takes: a run's status
// or its conclusion.
var runStatuses = []string{
	"queued", "completed", "in_progress", "requested", "waiting", "pending",
	"action_required", "cancelled", "failure", "neutral", "skipped", "stale",
	"success", "timed_out",
}

func newRunListCmd(s IO) *cobra.Command {
	var (
		branch, commit, event, status string
		limit                         int
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List recent workflow runs",
		Long: "List recent workflow runs, newest first.\n\n" +
			"The columns are status, conclusion, title, workflow, branch, event, run\n" +
			"ID and creation time. To find the runs of a pull request, filter by its\n" +
			"head branch (gh pr view) with --branch.\n\n" +
			"Unlike gh, --commit takes a full 40-digit SHA only, and there is no\n" +
			"--workflow, --user, --created or --all. With a filter, GitHub returns\n" +
			"the newest 1000 matching runs at most.",
		Args: cobra.NoArgs,
	}
	repo := addRepoFlag(cmd)
	js := addJSONFlag(cmd, runListFields...)
	cmd.Flags().StringVarP(&branch, "branch", "b", "", "Filter runs by branch")
	cmd.Flags().StringVarP(&commit, "commit", "c", "", "Filter runs by the full `SHA` of the commit")
	cmd.Flags().StringVarP(&event, "event", "e", "", "Filter runs by which `event` triggered the run")
	cmd.Flags().StringVarP(&status, "status", "s", "", "Filter runs by status or conclusion")
	cmd.Flags().IntVarP(&limit, "limit", "L", 20, "Maximum number of runs to fetch")
	cmd.RunE = func(c *cobra.Command, _ []string) error {
		if err := checkLimit(limit); err != nil {
			return err
		}
		q := url.Values{}
		if branch != "" {
			if err := checkBranch(branch); err != nil {
				return err
			}
			q.Set("branch", branch)
		}
		if commit != "" {
			if !fullSHARE.MatchString(commit) {
				return fmt.Errorf("invalid commit %q: expected a full 40-digit SHA", commit)
			}
			q.Set("head_sha", commit)
		}
		if event != "" {
			q.Set("event", event)
		}
		if status != "" {
			if err := checkEnum("status", status, runStatuses...); err != nil {
				return err
			}
			q.Set("status", status)
		}
		ctx := c.Context()
		api, err := newAPIClient(ctx, s)
		if err != nil {
			return err
		}
		runs, total, err := listIn[apiRun](ctx, api, repo.ref.path("actions", "runs"), q, "workflow_runs", limit)
		if err != nil {
			return err
		}
		if js.enabled() {
			rs := make([]record, len(runs))
			for i, r := range runs {
				rs[i] = runRecord(r)
			}
			if err := js.writeRecords(s.Out, rs); err != nil {
				return err
			}
		} else {
			rows := make([][]string, len(runs))
			for i, r := range runs {
				rows[i] = []string{
					r.Status, r.Conclusion, r.DisplayTitle, r.Name, r.HeadBranch, r.Event,
					strconv.FormatInt(r.ID, 10), r.CreatedAt,
				}
			}
			if err := writeRows(s.Out, rows); err != nil {
				return err
			}
			writeNoResults(s.ErrOut, len(rows), "runs")
		}
		// With a filter the API stops at maxFilteredRuns, while total_count
		// may count every match: don't point to runs --limit can't reach.
		if len(q) > 0 {
			total = min(total, maxFilteredRuns)
		}
		writeListTruncated(s.ErrOut, len(runs), total)
		return nil
	}
	return cmd
}

// maxFilteredRuns is how many runs the API returns for a filtered list.
const maxFilteredRuns = 1000

func newRunViewCmd(s IO) *cobra.Command {
	var (
		jobArg         string
		log, logFailed bool
		output         string
	)
	cmd := &cobra.Command{
		Use:   "view [<run-id>]",
		Short: "View a workflow run, its jobs and their logs",
		Long: `View a workflow run and the jobs of its latest attempt, or with --job one
job and its steps. Both IDs are in the URL of a job's page:
https://github.com/<owner>/<repo>/actions/runs/<run-id>/job/<job-id>.
With --job the run ID isn't needed, and is ignored if given.

After the run's fields, each job is a "job" row with its ID, name, status
and conclusion, followed by a "step" row (number, name, status, conclusion)
for each of its steps that didn't succeed and wasn't skipped. --job lists
every step.

--log prints the log of each job, or of the one --job names, and
--log-failed only of those that failed or timed out. Where it differs from
gh:

  - Each log follows the job's name, ID and conclusion, and is the job's
    whole log, as GitHub serves it: lines aren't prefixed with the job and
    step, and --log-failed isn't cut down to the failed steps.
  - Only the last 100000 bytes of each log are printed, as a failure is
    usually at the end; a note on stderr says how much came before. With
    --job, -o writes the whole log under GHZT_ROOT instead. A log over
    100 MiB is an error either way. The cap is per job, so for a run with
    many jobs --log-failed or --job prints much less than --log.
  - A job's log exists once the job has completed. A completed job that
    has none, as one that was skipped, gets a note on stderr instead.
  - There is no --attempt, --exit-status, --verbose or --web.

The token needs read access to Actions.`,
		Args: cobra.MaximumNArgs(1),
	}
	repo := addRepoFlag(cmd)
	js := addJSONFlag(cmd, runViewFields...)
	cmd.Flags().StringVarP(&jobArg, "job", "j", "", "View a specific job `ID` from a run")
	cmd.Flags().BoolVar(&log, "log", false, "View the log of the run's jobs, or of --job")
	cmd.Flags().BoolVar(&logFailed, "log-failed", false, "View the log of the jobs that failed")
	cmd.Flags().StringVarP(&output, "output", "o", "", "With --job, write its whole log to `file` under GHZT_ROOT")
	cmd.MarkFlagsMutuallyExclusive("log", "log-failed", "json")
	cmd.RunE = func(c *cobra.Command, args []string) error {
		var runID, jobID int64
		var err error
		switch {
		case jobArg != "":
			if jobID, err = parseActionsID("job", jobArg); err != nil {
				return err
			}
		case len(args) == 1:
			if runID, err = parseActionsID("run", args[0]); err != nil {
				return err
			}
		default:
			return errors.New("run ID or --job required")
		}
		wantLog := log || logFailed
		if output != "" && (!wantLog || jobID == 0) {
			return errors.New("-o needs --job with --log or --log-failed")
		}
		// Open the root first, so that a bad GHZT_ROOT fails before the
		// download.
		var root *workspace.Root
		if output != "" {
			if root, err = workspace.FromEnv(s.getenv); err != nil {
				return err
			}
			defer func() { _ = root.Close() }()
		}
		ctx := c.Context()
		api, err := newAPIClient(ctx, s)
		if err != nil {
			return err
		}
		var (
			run  apiRun
			jobs []apiJob
		)
		if jobID != 0 {
			var job apiJob
			if _, err := api.get(ctx, repo.ref.path("actions", "jobs", strconv.FormatInt(jobID, 10)), nil, &job); err != nil {
				return err
			}
			jobs, runID = []apiJob{job}, job.RunID
		}
		// The run itself is only shown without --job, or in --json.
		if jobID == 0 || js.enabled() {
			if _, err := api.get(ctx, repo.ref.path("actions", "runs", strconv.FormatInt(runID, 10)), nil, &run); err != nil {
				return err
			}
		}
		if jobID == 0 && (!js.enabled() || js.wants("jobs")) {
			// filter=latest, the API's default: the jobs of the latest attempt.
			path := repo.ref.path("actions", "runs", strconv.FormatInt(runID, 10), "jobs")
			if jobs, _, err = listIn[apiJob](ctx, api, path, nil, "jobs", 0); err != nil {
				return err
			}
		}
		switch {
		case js.enabled():
			r := runRecord(run)
			r["jobs"] = jobRecords(jobs)
			return js.writeRecord(s.Out, r)
		case wantLog:
			return writeJobLogs(ctx, s, api, repo.ref, jobs, logFailed, root, output)
		case jobID != 0:
			return writeJob(s.Out, jobs[0])
		default:
			return writeRun(s.Out, run, jobs)
		}
	}
	return cmd
}

// parseActionsID parses the ID of a run or a job, checked before it goes
// into a URL path.
func parseActionsID(what, s string) (int64, error) {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id < 1 {
		return 0, fmt.Errorf("invalid %s ID %q", what, s)
	}
	return id, nil
}

func runRecord(r apiRun) record {
	return record{
		"databaseId":   r.ID,
		"name":         r.Name,
		"displayTitle": r.DisplayTitle,
		"status":       r.Status,
		"conclusion":   r.Conclusion,
		"event":        r.Event,
		"headBranch":   r.HeadBranch,
		"headSha":      r.HeadSHA,
		"number":       r.RunNumber,
		"attempt":      r.RunAttempt,
		"url":          r.URL,
		"createdAt":    r.CreatedAt,
		"updatedAt":    r.UpdatedAt,
		"startedAt":    nullable(r.RunStartedAt),
	}
}

func jobRecords(jobs []apiJob) []record {
	out := make([]record, len(jobs))
	for i, j := range jobs {
		steps := make([]record, len(j.Steps))
		for k, st := range j.Steps {
			steps[k] = record{
				"name":        st.Name,
				"number":      st.Number,
				"status":      st.Status,
				"conclusion":  st.Conclusion,
				"startedAt":   nullable(st.StartedAt),
				"completedAt": nullable(st.CompletedAt),
			}
		}
		out[i] = record{
			"databaseId":  j.ID,
			"name":        j.Name,
			"status":      j.Status,
			"conclusion":  j.Conclusion,
			"steps":       steps,
			"url":         j.URL,
			"startedAt":   nullable(j.StartedAt),
			"completedAt": nullable(j.CompletedAt),
		}
	}
	return out
}

// stepRows returns a row per step of j that keep accepts.
func stepRows(j apiJob, keep func(apiStep) bool) [][]string {
	var rows [][]string
	for _, st := range j.Steps {
		if keep(st) {
			rows = append(rows, []string{"step", strconv.Itoa(st.Number), st.Name, st.Status, st.Conclusion})
		}
	}
	return rows
}

// writeRun prints the run, then its jobs, each followed by the steps that
// say why it isn't a success: the failed, cancelled and unfinished ones.
func writeRun(w io.Writer, run apiRun, jobs []apiJob) error {
	if err := writeFields(w,
		"title", run.DisplayTitle,
		"workflow", run.Name,
		"status", run.Status,
		"conclusion", run.Conclusion,
		"event", run.Event,
		"branch", run.HeadBranch,
		"sha", run.HeadSHA,
		"number", strconv.Itoa(run.RunNumber),
		"attempt", strconv.Itoa(run.RunAttempt),
		"id", strconv.FormatInt(run.ID, 10),
		"url", run.URL,
		"created", run.CreatedAt,
	); err != nil {
		return err
	}
	var rows [][]string
	for _, j := range jobs {
		rows = append(rows, []string{"job", strconv.FormatInt(j.ID, 10), j.Name, j.Status, j.Conclusion})
		rows = append(rows, stepRows(j, func(st apiStep) bool {
			return st.Conclusion != "success" && st.Conclusion != "skipped"
		})...)
	}
	if _, err := io.WriteString(w, "--\n"); err != nil {
		return err
	}
	return writeRows(w, rows)
}

// writeJob prints one job and all of its steps.
func writeJob(w io.Writer, j apiJob) error {
	if err := writeFields(w,
		"job", j.Name,
		"status", j.Status,
		"conclusion", j.Conclusion,
		"run", strconv.FormatInt(j.RunID, 10),
		"id", strconv.FormatInt(j.ID, 10),
		"url", j.URL,
		"started", j.StartedAt,
		"completed", j.CompletedAt,
	); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "--\n"); err != nil {
		return err
	}
	return writeRows(w, stepRows(j, func(apiStep) bool { return true }))
}

// jobFailed reports whether --log-failed shows the job's log.
func jobFailed(j apiJob) bool {
	return j.Conclusion == "failure" || j.Conclusion == "timed_out"
}

// writeJobLogs prints the log of each job, only the failed ones if
// failedOnly, each after the job's name, ID and conclusion. With root, the
// one job's whole log is written to output under it instead.
func writeJobLogs(ctx context.Context, s IO, api *apiClient, repo repoRef, jobs []apiJob, failedOnly bool, root *workspace.Root, output string) error {
	if failedOnly {
		jobs = slices.DeleteFunc(slices.Clone(jobs), func(j apiJob) bool { return !jobFailed(j) })
		if len(jobs) == 0 {
			writeNoResults(s.ErrOut, 0, "failed jobs")
			return nil
		}
	}
	// Checked for every job before any log is printed.
	for _, j := range jobs {
		if j.Status != "completed" {
			return fmt.Errorf("job %d (%s) is %s; its log is available once it has completed", j.ID, j.Name, j.Status)
		}
	}
	writeNoResults(s.ErrOut, len(jobs), "jobs")
	for _, j := range jobs {
		id := strconv.FormatInt(j.ID, 10)
		// The API answers with a redirect to where the log is stored, which
		// the client follows, without the token (auth.Transport).
		data, _, err := api.getRaw(ctx, repo.path("actions", "jobs", id, "logs"), nil, "application/vnd.github+json", maxFileBytes)
		if herr, ok := errors.AsType[*httpError](err); ok && herr.status == http.StatusNotFound {
			// The job itself was found, so it is the log that is missing, as
			// for a job that was skipped and never ran. The other jobs' logs
			// are still worth printing.
			_, _ = fmt.Fprintf(s.ErrOut, "no log found for job %s (%s, %s)\n", id, j.Name, j.Conclusion)
			continue
		}
		if err != nil {
			return err
		}
		if root != nil {
			if err := root.WriteFile(output, data); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(s.ErrOut, "wrote %d bytes to %s\n", len(data), output)
			return nil
		}
		if err := writeFields(s.Out, "job", j.Name, "id", id, "conclusion", j.Conclusion); err != nil {
			return err
		}
		tail, cut := logTail(data)
		if !bytes.HasSuffix(tail, []byte("\n")) {
			tail = append(slices.Clip(tail), '\n')
		}
		if _, err := fmt.Fprintf(s.Out, "--\n%s--\n", tail); err != nil {
			return err
		}
		if cut > 0 {
			_, _ = fmt.Fprintf(s.ErrOut, "… truncated, %d earlier bytes of the log of job %s; save all of it with --job %s --log -o <file>\n", cut, id, id)
		}
	}
	return nil
}

// maxLogSnapBytes is how far logTail moves its cut forward to reach the
// start of a line. Further than that, the line is so long that starting
// after it would leave out much of what the tail is there to show.
const maxLogSnapBytes = 4096

// logTail returns the last maxShowBytes of a log, from the start of a line
// where one is near, and how many bytes it left out before them.
func logTail(data []byte) ([]byte, int) {
	if len(data) <= maxShowBytes {
		return data, 0
	}
	cut := len(data) - maxShowBytes
	if data[cut-1] == '\n' {
		return data[cut:], cut
	}
	if i := bytes.IndexByte(data[cut:cut+maxLogSnapBytes], '\n'); i >= 0 && cut+i+1 < len(data) {
		cut += i + 1
	} else {
		// A long line: don't split a character. A rune is at most
		// utf8.UTFMax bytes; data that isn't UTF-8 is cut where it is.
		for i := 0; i < utf8.UTFMax-1 && cut < len(data) && !utf8.RuneStart(data[cut]); i++ {
			cut++
		}
	}
	return data[cut:], cut
}
