// Copyright (C) 2026 Vikas Sharma. Licensed under the repository LICENSE.
package testrunner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Program separates the artifact path from the working directory for fixtures.
type Program struct{ Path, Dir string }

// Executor separates build errors from runtime errors. It must return process
// failures and complete all output writes before returning. With
// Options.Parallel > 1 its methods are called concurrently.
type Executor interface {
	Build(context.Context, Test, io.Writer) (Program, error)
	Execute(context.Context, Program, io.Writer) error
}

type Options struct {
	// LogDir is a parent directory; each invocation gets a unique subdirectory.
	LogDir       string
	Timeout      time.Duration // Per program, including its build; zero disables it.
	Parallel     int           // Maximum programs in progress; zero means one.
	FailFast     bool          // Start no more programs; running ones finish.
	AllowNoCheck bool          // Also controls whether fail-fast stops on NOCHECK.
	// OnResult is called in completion order, never concurrently.
	OnResult func(Result) error
}

var unsafeLogName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// Run builds and executes up to opts.Parallel programs at a time, retaining
// partial results on interruption. Summary results keep the order of tests.
// Program failures are results; setup/reporting failures cancel the programs
// still running and are returned as errors. No program outlives Run.
func Run(ctx context.Context, tests []Test, executor Executor, opts Options) (summary Summary, err error) {
	started := time.Now()
	summary = Summary{Version: 1, Started: started.UTC(), Total: len(tests), NotRun: len(tests), Results: []Result{}}
	defer func() { summary.Duration = time.Since(started) }()
	if executor == nil {
		return summary, errors.New("no test executor")
	}
	if len(tests) == 0 {
		return summary, errors.New("no tests selected")
	}
	if opts.Timeout < 0 {
		return summary, errors.New("timeout cannot be negative")
	}
	if opts.Parallel < 0 {
		return summary, errors.New("parallel cannot be negative")
	}
	if err := ctx.Err(); err != nil {
		return summary, err
	}
	if opts.LogDir != "" {
		if err := os.MkdirAll(opts.LogDir, 0700); err != nil {
			return summary, err
		}
	}
	logs, err := os.MkdirTemp(opts.LogDir, "easifem-tests-")
	if err != nil {
		return summary, fmt.Errorf("create logs: %w", err)
	}
	summary.LogDir, err = filepath.Abs(logs)
	if err != nil {
		return summary, err
	}

	parallel := opts.Parallel
	if parallel == 0 {
		parallel = 1
	}
	if parallel > len(tests) {
		parallel = len(tests)
	}
	type completion struct {
		index  int
		result Result
		err    error
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan completion)
	start := func(index int) {
		test := tests[index]
		logPath := filepath.Join(summary.LogDir, fmt.Sprintf("%03d-%s.log", index+1, unsafeLogName.ReplaceAllString(filepath.Base(test.Path), "_")))
		go func() {
			result, err := runOne(runCtx, test, executor, opts.Timeout, logPath)
			done <- completion{index, result, err}
		}()
	}

	// Only this goroutine starts programs and handles results, so each result
	// is reported and checked for fail-fast before another program starts.
	completed := make([]*Result, len(tests))
	next, running, stop := 0, 0, false
	var runnerErr error
	for {
		for !stop && running < parallel && next < len(tests) && ctx.Err() == nil {
			start(next)
			next++
			running++
		}
		if running == 0 {
			break
		}
		c := <-done
		running--
		err := c.err
		if err == nil {
			completed[c.index] = &c.result
			if opts.OnResult != nil && runnerErr == nil {
				err = opts.OnResult(c.result)
			}
		}
		if err != nil {
			if runnerErr == nil {
				runnerErr = err
			}
			stop = true
			cancel()
			continue
		}
		if opts.FailFast && c.result.Status != Pass && c.result.Status != Skip && !(opts.AllowNoCheck && c.result.Status == NoCheck) {
			stop = true
		}
	}
	for _, result := range completed {
		if result != nil {
			summary.Results = append(summary.Results, *result)
		}
	}
	summary.NotRun = summary.Total - len(summary.Results)
	if runnerErr != nil {
		return summary, runnerErr
	}
	return summary, ctx.Err()
}

func runOne(parent context.Context, test Test, executor Executor, timeout time.Duration, logPath string) (result Result, err error) {
	started := time.Now()
	result = Result{Test: test, Log: logPath}
	defer func() { result.Duration = time.Since(started) }()
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return result, fmt.Errorf("open test log: %w", err)
	}
	defer func() {
		if closeErr := log.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	output := &checkedWriter{out: log}
	ctx := parent
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, timeout)
	}
	defer cancel()
	_, _ = fmt.Fprintf(output, "=== BUILD %s ===\n", test.Path)
	program, buildErr := executor.Build(ctx, test, output)
	var checks checkOutput
	runErr := error(nil)
	if buildErr == nil && ctx.Err() == nil {
		result.Executable = program.Path
		_, _ = fmt.Fprintln(output, "\n=== EXECUTE ===")
		runErr = executor.Execute(ctx, program, io.MultiWriter(output, &checks))
		checks.finish()
	}
	if output.err != nil {
		return result, fmt.Errorf("write log %s: %w", logPath, output.err)
	}
	result.Passed, result.Failed, result.Skipped = checks.passed, checks.failed, checks.skipped
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result.Status, result.Error = Timeout, ctx.Err().Error()
	case ctx.Err() != nil:
		result.Status, result.Error = Cancelled, ctx.Err().Error()
	case buildErr != nil:
		result.Status, result.Error = Compile, buildErr.Error()
	case runErr != nil:
		result.Status, result.Error = Crash, runErr.Error()
	default:
		result.Status, result.Error = checks.status()
	}
	return result, nil
}

// checkedWriter keeps log I/O failures distinct from a failing Fortran program.
type checkedWriter struct {
	out io.Writer
	err error
}

func (w *checkedWriter) Write(data []byte) (int, error) {
	n, err := w.out.Write(data)
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}
