package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var (
	testRun = map[string]any{
		"id": 30, "name": "CI", "display_title": "fix: the thing", "status": "completed",
		"conclusion": "failure", "event": "pull_request", "head_branch": "feat/x",
		"head_sha": "0123456789abcdef0123456789abcdef01234567", "run_number": 7, "run_attempt": 2,
		"html_url":   "https://github.com/o/r/actions/runs/30",
		"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:05:00Z",
		"run_started_at": "2026-12-01T00:01:00Z",
	}
	testJobOK = map[string]any{
		"id": 41, "run_id": 30, "name": "lint", "status": "completed", "conclusion": "success",
		"html_url":   "https://github.com/o/r/actions/runs/30/job/41",
		"started_at": "2026-12-01T00:01:00Z", "completed_at": "2026-12-01T00:02:00Z",
		"steps": []any{
			map[string]any{"name": "Set up job", "number": 1, "status": "completed", "conclusion": "success"},
		},
	}
	testJobFailed = map[string]any{
		"id": 42, "run_id": 30, "name": "test", "status": "completed", "conclusion": "failure",
		"html_url":   "https://github.com/o/r/actions/runs/30/job/42",
		"started_at": "2026-12-01T00:01:00Z", "completed_at": "2026-12-01T00:04:00Z",
		"steps": []any{
			map[string]any{"name": "Set up job", "number": 1, "status": "completed", "conclusion": "success"},
			map[string]any{"name": "Run go test", "number": 2, "status": "completed", "conclusion": "failure"},
			map[string]any{"name": "Upload", "number": 3, "status": "completed", "conclusion": "skipped"},
		},
	}
	testJobRunning = map[string]any{
		"id": 43, "run_id": 30, "name": "e2e", "status": "in_progress", "conclusion": nil,
		"steps": []any{
			map[string]any{"name": "Run e2e", "number": 1, "status": "in_progress", "conclusion": nil},
		},
	}
)

const testLog = "2026-12-01T00:03:00.0000000Z --- FAIL: TestX\n2026-12-01T00:03:01.0000000Z ##[error]Process completed with exit code 1.\n"

// runMux serves run 30 with the given jobs, and a log for each of them.
func runMux(jobs ...map[string]any) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /repos/o/r/actions/runs/30", reply(testRun))
	list := make([]any, len(jobs))
	for i, j := range jobs {
		list[i] = j
		id := j["id"].(int)
		mux.Handle(fmt.Sprintf("GET /repos/o/r/actions/jobs/%d", id), reply(j))
		mux.HandleFunc(fmt.Sprintf("GET /repos/o/r/actions/jobs/%d/logs", id), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = fmt.Fprintf(w, "log of job %d\n%s", id, testLog)
		})
	}
	mux.Handle("GET /repos/o/r/actions/runs/30/jobs", reply(map[string]any{"total_count": len(list), "jobs": list}))
	return mux
}

func TestRunList(t *testing.T) {
	mux := http.NewServeMux()
	var got url.Values
	mux.HandleFunc("GET /repos/o/r/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		reply(map[string]any{"total_count": 3, "workflow_runs": []any{testRun}})(w, r)
	})
	s := fakeGitHub(t, mux)
	sha := "0123456789abcdef0123456789abcdef01234567"
	code, stdout, stderr := runWith(s, "gh", "run", "list", "-R", "o/r", "-b", "feat/x", "-c", sha,
		"-e", "pull_request", "-s", "failure", "-L", "1")
	want := "completed\tfailure\tfix: the thing\tCI\tfeat/x\tpull_request\t30\t2026-12-01T00:00:00Z\n"
	wantErr := "… truncated, 2 more; raise --limit to see them\n"
	if code != exitOK || stdout != want || stderr != wantErr {
		t.Errorf("got (%d, %q, %q), want (0, %q, %q)", code, stdout, stderr, want, wantErr)
	}
	wantQuery := url.Values{
		"branch": {"feat/x"}, "head_sha": {sha}, "event": {"pull_request"}, "status": {"failure"},
		"per_page": {"1"}, "page": {"1"},
	}
	if got.Encode() != wantQuery.Encode() {
		t.Errorf("query = %q, want %q", got.Encode(), wantQuery.Encode())
	}

	code, stdout, stderr = runWith(s, "gh", "run", "list", "-R", "o/r", "-L", "1", "--json", "databaseId,conclusion,startedAt")
	if code != exitOK {
		t.Fatalf("--json: exit %d: %s", code, stderr)
	}
	rs := decode[[]map[string]any](t, stdout)
	if len(rs) != 1 || len(rs[0]) != 3 || rs[0]["databaseId"] != 30.0 || rs[0]["conclusion"] != "failure" ||
		rs[0]["startedAt"] != "2026-12-01T00:01:00Z" {
		t.Errorf("--json: got %v", rs)
	}
}

func TestRunListPages(t *testing.T) {
	mux := http.NewServeMux()
	var pages []string
	mux.HandleFunc("GET /repos/o/r/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		pages = append(pages, r.URL.Query().Get("page")+"/"+r.URL.Query().Get("per_page"))
		runs := make([]any, 100)
		for i := range runs {
			runs[i] = testRun
		}
		reply(map[string]any{"total_count": 150, "workflow_runs": runs})(w, r)
	})
	s := fakeGitHub(t, mux)
	code, stdout, stderr := runWith(s, "gh", "run", "list", "-R", "o/r", "-L", "120")
	if code != exitOK || strings.Count(stdout, "\n") != 120 || stderr != "… truncated, 30 more; raise --limit to see them\n" {
		t.Errorf("got (%d, %d rows, %q)", code, strings.Count(stdout, "\n"), stderr)
	}
	if strings.Join(pages, " ") != "1/100 2/100" {
		t.Errorf("pages = %v", pages)
	}
}

func TestRunListEmptyAndErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /repos/o/r/actions/runs", reply(map[string]any{"total_count": 0, "workflow_runs": []any{}}))
	mux.Handle("GET /repos/o/bad/actions/runs", reply(map[string]any{"message": "odd"}))
	s := fakeGitHub(t, mux)
	code, stdout, stderr := runWith(s, "gh", "run", "list", "-R", "o/r")
	if code != exitOK || stdout != "" || stderr != "no runs found\n" {
		t.Errorf("empty: got (%d, %q, %q)", code, stdout, stderr)
	}
	code, stdout, _ = runWith(s, "gh", "run", "list", "-R", "o/r", "--json", "status")
	if code != exitOK || stdout != "[]\n" {
		t.Errorf("empty --json: got (%d, %q)", code, stdout)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-c", "0123456"}, "expected a full 40-digit SHA"},
		{[]string{"-s", "bogus"}, `invalid argument "bogus" for --status`},
		{[]string{"-b", "a b"}, `invalid branch name "a b"`},
		{[]string{"-L", "0"}, "invalid limit: 0"},
	} {
		code, _, stderr := runWith(s, append([]string{"gh", "run", "list", "-R", "o/r"}, tc.args...)...)
		if code != exitError || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v: got (%d, %q), want %q", tc.args, code, stderr, tc.want)
		}
	}
	code, _, stderr = runWith(s, "gh", "run", "list", "-R", "o/bad")
	if code != exitError || !strings.Contains(stderr, "has no total_count") {
		t.Errorf("unexpected response: got (%d, %q)", code, stderr)
	}
}

func TestRunView(t *testing.T) {
	s := fakeGitHub(t, runMux(testJobOK, testJobFailed, testJobRunning))
	code, stdout, stderr := runWith(s, "gh", "run", "view", "30", "-R", "o/r")
	want := "title:\tfix: the thing\nworkflow:\tCI\nstatus:\tcompleted\nconclusion:\tfailure\n" +
		"event:\tpull_request\nbranch:\tfeat/x\nsha:\t0123456789abcdef0123456789abcdef01234567\n" +
		"number:\t7\nattempt:\t2\nid:\t30\nurl:\thttps://github.com/o/r/actions/runs/30\n" +
		"created:\t2026-12-01T00:00:00Z\n--\n" +
		"job\t41\tlint\tcompleted\tsuccess\n" +
		"job\t42\ttest\tcompleted\tfailure\n" +
		"step\t2\tRun go test\tcompleted\tfailure\n" +
		"job\t43\te2e\tin_progress\t\n" +
		"step\t1\tRun e2e\tin_progress\t\n"
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("got (%d, %q, %q), want (0, %q, \"\")", code, stdout, stderr, want)
	}

	// --job needs no run ID, ignores one, and lists every step.
	want = "job:\ttest\nstatus:\tcompleted\nconclusion:\tfailure\nrun:\t30\nid:\t42\n" +
		"url:\thttps://github.com/o/r/actions/runs/30/job/42\n" +
		"started:\t2026-12-01T00:01:00Z\ncompleted:\t2026-12-01T00:04:00Z\n--\n" +
		"step\t1\tSet up job\tcompleted\tsuccess\n" +
		"step\t2\tRun go test\tcompleted\tfailure\n" +
		"step\t3\tUpload\tcompleted\tskipped\n"
	for _, args := range [][]string{{"--job", "42"}, {"999", "--job", "42"}} {
		code, stdout, stderr = runWith(s, append([]string{"gh", "run", "view", "-R", "o/r"}, args...)...)
		if code != exitOK || stdout != want || stderr != "" {
			t.Errorf("%v: got (%d, %q, %q), want (0, %q, \"\")", args, code, stdout, stderr, want)
		}
	}
}

func TestRunViewJSON(t *testing.T) {
	s := fakeGitHub(t, runMux(testJobOK, testJobFailed))
	code, stdout, stderr := runWith(s, "gh", "run", "view", "30", "-R", "o/r", "--json", "databaseId,attempt,jobs")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	got := decode[map[string]any](t, stdout)
	jobs, _ := got["jobs"].([]any)
	if len(got) != 3 || got["databaseId"] != 30.0 || got["attempt"] != 2.0 || len(jobs) != 2 {
		t.Fatalf("got %v", got)
	}
	job, _ := jobs[1].(map[string]any)
	steps, _ := job["steps"].([]any)
	if job["databaseId"] != 42.0 || job["conclusion"] != "failure" || len(steps) != 3 {
		t.Errorf("jobs[1] = %v", job)
	}

	// With --job, the run is the job's and jobs holds that job only.
	code, stdout, stderr = runWith(s, "gh", "run", "view", "-R", "o/r", "--job", "42", "--json", "headBranch,jobs")
	if code != exitOK {
		t.Fatalf("--job: exit %d: %s", code, stderr)
	}
	got = decode[map[string]any](t, stdout)
	if jobs, _ := got["jobs"].([]any); got["headBranch"] != "feat/x" || len(jobs) != 1 {
		t.Errorf("--job: got %v", got)
	}
}

func TestRunViewLog(t *testing.T) {
	s := fakeGitHub(t, runMux(testJobOK, testJobFailed))
	block := func(name string, id int, conclusion string) string {
		return fmt.Sprintf("job:\t%s\nid:\t%d\nconclusion:\t%s\n--\nlog of job %d\n%s--\n", name, id, conclusion, id, testLog)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"30", "--log"}, block("lint", 41, "success") + block("test", 42, "failure")},
		{[]string{"30", "--log-failed"}, block("test", 42, "failure")},
		{[]string{"--job", "41", "--log"}, block("lint", 41, "success")},
		{[]string{"--job", "42", "--log-failed"}, block("test", 42, "failure")},
	} {
		code, stdout, stderr := runWith(s, append([]string{"gh", "run", "view", "-R", "o/r"}, tc.args...)...)
		if code != exitOK || stdout != tc.want || stderr != "" {
			t.Errorf("%v: got (%d, %q, %q), want (0, %q, \"\")", tc.args, code, stdout, stderr, tc.want)
		}
	}
	code, stdout, stderr := runWith(s, "gh", "run", "view", "-R", "o/r", "--job", "41", "--log-failed")
	if code != exitOK || stdout != "" || stderr != "no failed jobs found\n" {
		t.Errorf("--log-failed on a passing job: got (%d, %q, %q)", code, stdout, stderr)
	}
}

func TestRunViewLogNotCompleted(t *testing.T) {
	s := fakeGitHub(t, runMux(testJobFailed, testJobRunning))
	code, stdout, stderr := runWith(s, "gh", "run", "view", "30", "-R", "o/r", "--log")
	if code != exitError || stdout != "" || !strings.Contains(stderr, "job 43 (e2e) is in_progress") {
		t.Errorf("--log: got (%d, %q, %q)", code, stdout, stderr)
	}
	// The failed job's log is there while another job is still running.
	code, stdout, stderr = runWith(s, "gh", "run", "view", "30", "-R", "o/r", "--log-failed")
	if code != exitOK || !strings.HasPrefix(stdout, "job:\ttest\nid:\t42\n") || stderr != "" {
		t.Errorf("--log-failed: got (%d, %q, %q)", code, stdout, stderr)
	}
}

// A job that was skipped is completed but has no log: the API answers 404.
func TestRunViewLogMissing(t *testing.T) {
	skipped := map[string]any{
		"id": 44, "run_id": 30, "name": "deploy", "status": "completed", "conclusion": "skipped",
		"steps": []any{},
	}
	mux := http.NewServeMux()
	mux.Handle("GET /repos/o/r/actions/runs/30", reply(testRun))
	mux.Handle("GET /repos/o/r/actions/runs/30/jobs", reply(map[string]any{"total_count": 2, "jobs": []any{skipped, testJobFailed}}))
	mux.Handle("GET /repos/o/r/actions/jobs/44", reply(skipped))
	mux.HandleFunc("GET /repos/o/r/actions/jobs/44/logs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	})
	mux.HandleFunc("GET /repos/o/r/actions/jobs/42/logs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(testLog))
	})
	s := fakeGitHub(t, mux)
	root := t.TempDir()
	getenv := s.Getenv
	s.Getenv = func(k string) string {
		if k == "GHZT_ROOT" {
			return root
		}
		return getenv(k)
	}
	wantErr := "no log found for job 44 (deploy, skipped)\n"

	// The log of the job after it is still printed.
	code, stdout, stderr := runWith(s, "gh", "run", "view", "30", "-R", "o/r", "--log")
	want := "job:\ttest\nid:\t42\nconclusion:\tfailure\n--\n" + testLog + "--\n"
	if code != exitOK || stdout != want || stderr != wantErr {
		t.Errorf("got (%d, %q, %q), want (0, %q, %q)", code, stdout, stderr, want, wantErr)
	}

	code, stdout, stderr = runWith(s, "gh", "run", "view", "-R", "o/r", "--job", "44", "--log", "-o", "44.txt")
	if code != exitOK || stdout != "" || stderr != wantErr {
		t.Errorf("-o: got (%d, %q, %q), want (0, \"\", %q)", code, stdout, stderr, wantErr)
	}
	if _, err := os.Stat(filepath.Join(root, "44.txt")); !os.IsNotExist(err) {
		t.Errorf("-o wrote a file for a job without a log: %v", err)
	}
}

func TestRunListFilteredTotal(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/o/r/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		runs := []any{}
		// As the API does with a filter: nothing past the first 1000 runs.
		if page, _ := strconv.Atoi(r.URL.Query().Get("page")); page <= 10 {
			for range 100 {
				runs = append(runs, testRun)
			}
		}
		reply(map[string]any{"total_count": 5000, "workflow_runs": runs})(w, r)
	})
	s := fakeGitHub(t, mux)
	code, stdout, stderr := runWith(s, "gh", "run", "list", "-R", "o/r", "-b", "main", "-L", "100")
	wantErr := "… truncated, 900 more; raise --limit to see them\n"
	if code != exitOK || strings.Count(stdout, "\n") != 100 || stderr != wantErr {
		t.Errorf("filtered: got (%d, %d rows, %q), want (0, 100 rows, %q)", code, strings.Count(stdout, "\n"), stderr, wantErr)
	}
	// Every run the API returns was listed, so there is nothing to raise
	// --limit for.
	code, stdout, stderr = runWith(s, "gh", "run", "list", "-R", "o/r", "-b", "main", "-L", "2000")
	if code != exitOK || strings.Count(stdout, "\n") != 1000 || stderr != "" {
		t.Errorf("filtered, all 1000: got (%d, %d rows, %q), want (0, 1000 rows, \"\")", code, strings.Count(stdout, "\n"), stderr)
	}
	code, stdout, stderr = runWith(s, "gh", "run", "list", "-R", "o/r", "-L", "100")
	wantErr = "… truncated, 4900 more; raise --limit to see them\n"
	if code != exitOK || strings.Count(stdout, "\n") != 100 || stderr != wantErr {
		t.Errorf("unfiltered: got (%d, %d rows, %q), want (0, 100 rows, %q)", code, strings.Count(stdout, "\n"), stderr, wantErr)
	}
}

func TestRunViewLogTruncatedAndOutput(t *testing.T) {
	// The cut falls right after the first line, so the tail starts at the second.
	first := strings.Repeat("a", 50) + "\n"
	rest := strings.Repeat("b", maxShowBytes-10) + "\nlast line"
	mux := runMux()
	mux.Handle("GET /repos/o/r/actions/jobs/42", reply(testJobFailed))
	mux.HandleFunc("GET /repos/o/r/actions/jobs/42/logs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(first + rest))
	})
	s := fakeGitHub(t, mux)
	root := t.TempDir()
	getenv := s.Getenv
	s.Getenv = func(k string) string {
		if k == "GHZT_ROOT" {
			return root
		}
		return getenv(k)
	}

	code, stdout, stderr := runWith(s, "gh", "run", "view", "-R", "o/r", "--job", "42", "--log")
	want := "job:\ttest\nid:\t42\nconclusion:\tfailure\n--\n" + rest + "\n--\n"
	wantErr := "… truncated, 51 earlier bytes of the log of job 42; save all of it with --job 42 --log -o <file>\n"
	if code != exitOK || stdout != want || stderr != wantErr {
		t.Errorf("got (%d, %d bytes, %q), want (0, %d bytes, %q)", code, len(stdout), stderr, len(want), wantErr)
	}

	code, stdout, stderr = runWith(s, "gh", "run", "view", "-R", "o/r", "--job", "42", "--log", "-o", "logs/42.txt")
	wantErr = fmt.Sprintf("wrote %d bytes to logs/42.txt\n", len(first+rest))
	if code != exitOK || stdout != "" || stderr != wantErr {
		t.Errorf("-o: got (%d, %q, %q), want (0, \"\", %q)", code, stdout, stderr, wantErr)
	}
	got, err := os.ReadFile(filepath.Join(root, "logs", "42.txt")) //nolint:gosec // G304: a path under the test temp dir.
	if err != nil || string(got) != first+rest {
		t.Errorf("file = %d bytes, %v; want %d bytes", len(got), err, len(first+rest))
	}

	code, _, stderr = runWith(s, "gh", "run", "view", "-R", "o/r", "--job", "42", "--log", "-o", "../42.txt")
	if code != exitError || !strings.Contains(stderr, "outside") {
		t.Errorf("-o outside the root: got (%d, %q)", code, stderr)
	}
}

func TestLogTail(t *testing.T) {
	// One line longer than the cap: cut on a character boundary.
	data := []byte("é" + strings.Repeat("a", maxShowBytes-1))
	tail, cut := logTail(data)
	if cut != 2 || len(tail) != maxShowBytes-1 {
		t.Errorf("long line: cut %d, tail %d bytes", cut, len(tail))
	}
	// A line that long isn't skipped: starting after it would leave "X" only.
	data = []byte(strings.Repeat("a", 2*maxShowBytes) + "\nX")
	if tail, cut := logTail(data); cut != maxShowBytes+2 || len(tail) != maxShowBytes {
		t.Errorf("long line before a short one: cut %d, tail %d bytes", cut, len(tail))
	}
	// A cut inside a line moves on to the start of the next one.
	data = []byte(strings.Repeat("a", 20) + "\n" + strings.Repeat("b", maxShowBytes-11) + "\nend\n")
	if tail, cut := logTail(data); cut != 21 || len(tail) != maxShowBytes-6 {
		t.Errorf("mid-line: cut %d, tail %d bytes", cut, len(tail))
	}
	if tail, cut := logTail([]byte("short\n")); cut != 0 || string(tail) != "short\n" {
		t.Errorf("short: cut %d, tail %q", cut, tail)
	}
}

// The API redirects a log request to a storage host, which must be followed
// without the token.
func TestRunViewLogRedirect(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization sent to the storage host: %q", got)
		}
		_, _ = w.Write([]byte("stored log\n"))
	}))
	t.Cleanup(storage.Close)
	mux := http.NewServeMux()
	mux.Handle("GET /repos/o/r/actions/jobs/42", reply(testJobFailed))
	mux.HandleFunc("GET /repos/o/r/actions/jobs/42/logs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/log?sig=x", http.StatusFound)
	})
	s := fakeGitHub(t, mux)
	api := s.Transport
	s.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if "http://"+req.URL.Host == storage.URL {
			return http.DefaultTransport.RoundTrip(req)
		}
		return api.RoundTrip(req)
	})
	code, stdout, stderr := runWith(s, "gh", "run", "view", "-R", "o/r", "--job", "42", "--log")
	want := "job:\ttest\nid:\t42\nconclusion:\tfailure\n--\nstored log\n--\n"
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("got (%d, %q, %q), want (0, %q, \"\")", code, stdout, stderr, want)
	}
}

func TestRunViewErrors(t *testing.T) {
	mux := runMux(testJobFailed)
	mux.HandleFunc("GET /repos/o/r/actions/runs/404", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	})
	s := fakeGitHub(t, mux)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "run ID or --job required"},
		{[]string{"abc"}, `invalid run ID "abc"`},
		{[]string{"../30"}, `invalid run ID "../30"`},
		{[]string{"--job", "0"}, `invalid job ID "0"`},
		{[]string{"30", "31"}, "accepts at most 1 arg(s)"},
		{[]string{"30", "--log", "--log-failed"}, "none of the others can be"},
		{[]string{"30", "--log", "--json", "jobs"}, "none of the others can be"},
		{[]string{"30", "--log", "-o", "x"}, "-o needs --job with --log or --log-failed"},
		{[]string{"--job", "42", "-o", "x"}, "-o needs --job with --log or --log-failed"},
		{[]string{"404"}, "HTTP 404: Not Found (GET /repos/o/r/actions/runs/404)"},
	} {
		code, stdout, stderr := runWith(s, append([]string{"gh", "run", "view", "-R", "o/r"}, tc.args...)...)
		if code != exitError || stdout != "" || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v: got (%d, %q, %q), want %q", tc.args, code, stdout, stderr, tc.want)
		}
	}
}
