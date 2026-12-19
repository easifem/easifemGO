// Copyright (C) 2026 Vikas Sharma. Licensed under the repository LICENSE.
package testrunner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeExecutor struct {
	build   func(context.Context, Test, io.Writer) (Program, error)
	execute func(context.Context, Program, io.Writer) error
}

func (e fakeExecutor) Build(ctx context.Context, test Test, out io.Writer) (Program, error) {
	if e.build != nil {
		return e.build(ctx, test, out)
	}
	return Program{Path: test.Path + ".out", Dir: test.Dir}, nil
}
func (e fakeExecutor) Execute(ctx context.Context, p Program, out io.Writer) error {
	return e.execute(ctx, p, out)
}

func fakeTests(root string) []Test {
	return []Test{{Path: filepath.Join(root, "A_test_1.F90"), Dir: root, Relative: "A_test_1.F90"}, {Path: filepath.Join(root, "B_test_1.F90"), Dir: root, Relative: "B_test_1.F90"}}
}

func TestFailuresAreSeparatedAndLogsAreRetained(t *testing.T) {
	tests := fakeTests(t.TempDir())
	executions := 0
	executor := fakeExecutor{
		build: func(ctx context.Context, test Test, out io.Writer) (Program, error) {
			fmt.Fprintln(out, "ok 1 - build output is not an execution check")
			if test.Relative == "A_test_1.F90" {
				return Program{}, errors.New("compiler failed")
			}
			return Program{Path: test.Path + ".out", Dir: test.Dir}, nil
		},
		execute: func(ctx context.Context, p Program, out io.Writer) error {
			executions++
			fmt.Fprintln(out, "ok 1")
			return errors.New("program crashed after reporting success")
		},
	}
	summary, err := Run(context.Background(), tests, executor, Options{LogDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if executions != 1 || summary.Results[0].Status != Compile || summary.Results[1].Status != Crash {
		t.Fatalf("unexpected results: %+v", summary)
	}
	if summary.Results[0].Passed != 0 {
		t.Fatal("build output was parsed as checks")
	}
	for _, result := range summary.Results {
		data, err := os.ReadFile(result.Log)
		if err != nil || !strings.Contains(string(data), "=== BUILD") {
			t.Fatalf("missing log: %v", err)
		}
	}
	if summary.Bad(false) != 2 {
		t.Fatal("failures counted as successful")
	}
}

func TestTimeoutAndCancellation(t *testing.T) {
	tests := fakeTests(t.TempDir())
	executor := fakeExecutor{execute: func(ctx context.Context, p Program, out io.Writer) error { <-ctx.Done(); return ctx.Err() }}
	summary, err := Run(context.Background(), tests[:1], executor, Options{LogDir: t.TempDir(), Timeout: time.Millisecond})
	if err != nil || summary.Results[0].Status != Timeout {
		t.Fatalf("timeout: %+v, %v", summary, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	executor.build = func(ctx context.Context, test Test, out io.Writer) (Program, error) {
		cancel()
		return Program{}, ctx.Err()
	}
	summary, err = Run(ctx, tests, executor, Options{LogDir: t.TempDir()})
	if !errors.Is(err, context.Canceled) || len(summary.Results) != 1 || summary.Results[0].Status != Cancelled || summary.NotRun != 1 {
		t.Fatalf("cancellation: %+v, %v", summary, err)
	}
}

func TestNoChecksAndFailFastPolicy(t *testing.T) {
	tests := fakeTests(t.TempDir())
	executor := fakeExecutor{execute: func(ctx context.Context, p Program, out io.Writer) error { return nil }}
	summary, err := Run(context.Background(), tests, executor, Options{LogDir: t.TempDir(), FailFast: true})
	if err != nil || summary.NotRun != 1 || summary.Bad(false) != 2 {
		t.Fatalf("fail fast: %+v, %v", summary, err)
	}
	summary, err = Run(context.Background(), tests, executor, Options{LogDir: t.TempDir(), FailFast: true, AllowNoCheck: true})
	if err != nil || summary.NotRun != 0 || summary.Bad(true) != 0 || summary.Results[0].Status != NoCheck {
		t.Fatalf("allow unchecked: %+v, %v", summary, err)
	}
}

func manyFakeTests(root string, n int) []Test {
	tests := make([]Test, n)
	for i := range tests {
		name := fmt.Sprintf("T_test_%02d.F90", i)
		tests[i] = Test{Path: filepath.Join(root, name), Dir: root, Relative: name}
	}
	return tests
}

// testContext keeps a scheduling bug from hanging the test suite.
func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestParallelLimit(t *testing.T) {
	for _, parallel := range []int{0, 1, 3} {
		limit := parallel
		if limit == 0 {
			limit = 1
		}
		var mu sync.Mutex
		active, peak := 0, 0
		full := make(chan struct{})
		executor := fakeExecutor{
			build: func(ctx context.Context, test Test, out io.Writer) (Program, error) {
				mu.Lock()
				active++
				if active > peak {
					peak = active
					if peak == limit {
						close(full)
					}
				}
				mu.Unlock()
				return Program{Path: test.Path}, nil
			},
			execute: func(ctx context.Context, p Program, out io.Writer) error {
				// Nothing finishes until the limit has been reached.
				select {
				case <-full:
				case <-ctx.Done():
					return ctx.Err()
				}
				fmt.Fprintln(out, "ok 1")
				mu.Lock()
				active--
				mu.Unlock()
				return nil
			},
		}
		summary, err := Run(testContext(t), manyFakeTests(t.TempDir(), 9), executor, Options{LogDir: t.TempDir(), Parallel: parallel})
		if err != nil || summary.Bad(false) != 0 || len(summary.Results) != 9 {
			t.Fatalf("parallel=%d: %+v, %v", parallel, summary, err)
		}
		if peak != limit {
			t.Fatalf("parallel=%d: at most %d programs ran together", parallel, peak)
		}
	}
}

func TestParallelResultsKeepTestOrder(t *testing.T) {
	tests := fakeTests(t.TempDir())
	firstReported := make(chan struct{})
	executor := fakeExecutor{execute: func(ctx context.Context, p Program, out io.Writer) error {
		if p.Path == tests[0].Path+".out" {
			select {
			case <-firstReported:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		fmt.Fprintln(out, "ok 1 -", filepath.Base(p.Path))
		return nil
	}}
	var reported []string
	summary, err := Run(testContext(t), tests, executor, Options{LogDir: t.TempDir(), Parallel: 2, OnResult: func(r Result) error {
		reported = append(reported, r.Test.Relative)
		if len(reported) == 1 {
			close(firstReported)
		}
		return nil
	}})
	if err != nil || len(reported) != 2 || len(summary.Results) != 2 {
		t.Fatalf("%v, %+v, %v", reported, summary, err)
	}
	if reported[0] != tests[1].Relative {
		t.Fatalf("results were not reported as they finished: %v", reported)
	}
	for i, result := range summary.Results {
		if result.Test != tests[i] {
			t.Fatalf("summary is not in test order: %+v", summary.Results)
		}
		data, err := os.ReadFile(result.Log)
		if err != nil || !strings.Contains(string(data), "ok 1 - "+tests[i].Relative+".out") {
			t.Fatalf("wrong log for %s: %v\n%s", tests[i].Relative, err, data)
		}
	}
}

func TestParallelFailFastFinishesRunningPrograms(t *testing.T) {
	tests := manyFakeTests(t.TempDir(), 4)
	secondStarted, failureReported := make(chan struct{}), make(chan struct{})
	executor := fakeExecutor{execute: func(ctx context.Context, p Program, out io.Writer) error {
		started, line := secondStarted, "not ok 1"
		if p.Path == tests[1].Path+".out" {
			close(secondStarted)
			started, line = failureReported, "ok 1"
		}
		select {
		case <-started:
		case <-ctx.Done():
			return ctx.Err()
		}
		fmt.Fprintln(out, line)
		return nil
	}}
	summary, err := Run(testContext(t), tests, executor, Options{LogDir: t.TempDir(), Parallel: 2, FailFast: true, OnResult: func(r Result) error {
		if r.Status == Fail {
			close(failureReported)
		}
		return nil
	}})
	if err != nil || len(summary.Results) != 2 || summary.NotRun != 2 {
		t.Fatalf("%+v, %v", summary, err)
	}
	if summary.Results[0].Status != Fail || summary.Results[1].Status != Pass {
		t.Fatalf("running program did not finish: %+v", summary.Results)
	}
}

func TestParallelCancellationStopsAllRunningPrograms(t *testing.T) {
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	var started sync.WaitGroup
	started.Add(2)
	go func() { started.Wait(); cancel() }()
	executor := fakeExecutor{execute: func(ctx context.Context, p Program, out io.Writer) error {
		started.Done()
		<-ctx.Done()
		return ctx.Err()
	}}
	summary, err := Run(ctx, manyFakeTests(t.TempDir(), 4), executor, Options{LogDir: t.TempDir(), Parallel: 2})
	if !errors.Is(err, context.Canceled) || len(summary.Results) != 2 || summary.NotRun != 2 {
		t.Fatalf("%+v, %v", summary, err)
	}
	for _, result := range summary.Results {
		if result.Status != Cancelled {
			t.Fatalf("unexpected status: %+v", result)
		}
	}
}

func TestParallelRunnerErrorCancelsRunningPrograms(t *testing.T) {
	tests := manyFakeTests(t.TempDir(), 4)
	secondStarted := make(chan struct{})
	executor := fakeExecutor{execute: func(ctx context.Context, p Program, out io.Writer) error {
		if p.Path == tests[1].Path+".out" {
			close(secondStarted)
			<-ctx.Done()
			return ctx.Err()
		}
		select {
		case <-secondStarted:
		case <-ctx.Done():
			return ctx.Err()
		}
		fmt.Fprintln(out, "ok 1")
		return nil
	}}
	broken := errors.New("cannot print result")
	calls := 0
	summary, err := Run(testContext(t), tests, executor, Options{LogDir: t.TempDir(), Parallel: 2, OnResult: func(Result) error {
		calls++
		return broken
	}})
	if !errors.Is(err, broken) || calls != 1 || len(summary.Results) != 2 || summary.NotRun != 2 {
		t.Fatalf("calls=%d, %+v, %v", calls, summary, err)
	}
	if summary.Results[0].Status != Pass || summary.Results[1].Status != Cancelled {
		t.Fatalf("partial results: %+v", summary.Results)
	}
}

func TestNegativeParallelIsRejected(t *testing.T) {
	executor := fakeExecutor{execute: func(context.Context, Program, io.Writer) error { return nil }}
	if _, err := Run(context.Background(), fakeTests(t.TempDir()), executor, Options{LogDir: t.TempDir(), Parallel: -1}); err == nil {
		t.Fatal("negative parallel accepted")
	}
}
