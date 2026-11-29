//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// jobExitDelay is how long the slow jobs below take to return once their context
// is canceled, so that a stop that doesn't wait for them returns first.
const jobExitDelay = 100 * time.Millisecond

// slowToStop returns a job that ends when its context does, but only after
// jobExitDelay, and sets exited when it has. It stands for a git command that
// takes a moment to die. The job fails with the cause of the cancellation.
func slowToStop(ctx context.Context, exited *atomic.Bool) *job[[]byte] {
	return start(ctx, func(ctx context.Context) ([]byte, error) {
		<-ctx.Done()
		time.Sleep(jobExitDelay)
		exited.Store(true)

		return nil, context.Cause(ctx)
	})
}

var errScan = errors.New("scan failed")

func TestJobWaitReturnsTheResult(t *testing.T) {
	t.Parallel()

	got, err := start(t.Context(), func(context.Context) (string, error) { return "result", nil }).wait()
	if got != "result" || err != nil {
		t.Errorf("wait = (%q, %v), want (\"result\", nil)", got, err)
	}

	_, err = start(t.Context(), func(context.Context) (string, error) { return "", errBoom }).wait()
	if !errors.Is(err, errBoom) {
		t.Errorf("wait error = %v, want %v", err, errBoom)
	}
}

func TestJobStopWaitsForTheJob(t *testing.T) {
	t.Parallel()

	var exited atomic.Bool

	slow := slowToStop(t.Context(), &exited)

	slow.stop()

	if !exited.Load() {
		t.Error("stop returned before the job did")
	}

	_, err := slow.wait()
	if !errors.Is(err, errJobStopped) {
		t.Errorf("the job saw the cause %v, want errJobStopped", err)
	}

	// A second stop, and one for a job that finished by itself, are no-ops.
	slow.stop()

	done := start(t.Context(), func(context.Context) (int, error) { return 1, nil })

	_, _ = done.wait()

	done.stop()

	var none *job[int]

	none.stop()
}

// TestJobForwardsASignal checks that the cancellation of the parent context
// reaches the job with its cause, which is how a git command gets the same signal.
func TestJobForwardsASignal(t *testing.T) {
	t.Parallel()

	parent, cancel := context.WithCancelCause(t.Context())

	var exited atomic.Bool

	slow := slowToStop(parent, &exited)

	cancel(newSignalError(syscall.SIGTERM))

	_, err := slow.wait()

	sigErr, ok := errors.AsType[*signalError](err)
	if !ok || sigErr.sig != syscall.SIGTERM {
		t.Errorf("the job saw the cause %v, want the SIGTERM that canceled the parent", err)
	}

	if !exited.Load() {
		t.Error("wait returned before the job did")
	}
}

// failingGit is a git that can't start any command.
func failingGit() git {
	return git{bin: "/nonexistent/git", dir: "", env: nil}
}

// TestSeedStopsTheListingWhenItEndsEarly checks that seed leaves no listing
// behind where it ends before it needs the result: the configuration says that
// seeding doesn't apply here, or it can't be read.
func TestSeedStopsTheListingWhenItEndsEarly(t *testing.T) {
	t.Parallel()

	t.Run("sparse checkout", func(t *testing.T) {
		t.Parallel()

		fix := newSeedFixture(t, eligibleSetup, "core.sparseCheckout", "true")

		var exited atomic.Bool

		seed := fix.seeder()
		seed.listing = slowToStop(t.Context(), &exited)

		cloned, err := seed.seed(t.Context(), fix.oid)
		if err != nil || len(cloned) != 0 {
			t.Errorf("seed = (%q, %v), want nothing cloned and no error", cloned, err)
		}

		if !exited.Load() {
			t.Error("seed returned while the listing still ran")
		}
	})

	t.Run("failing configuration", func(t *testing.T) {
		t.Parallel()

		fix := newSeedFixture(t, eligibleSetup)

		var exited atomic.Bool

		seed := fix.seeder()
		seed.dst = failingGit()
		seed.listing = slowToStop(t.Context(), &exited)

		_, err := seed.seed(t.Context(), fix.oid)
		if err == nil {
			t.Error("seed succeeded without a git")
		}

		if !exited.Load() {
			t.Error("seed returned while the listing still ran")
		}
	})
}

// TestSeedUsesTheListingItWasGiven checks that seed takes the listing of its
// caller, whose output and error it treats as it would those of its own.
func TestSeedUsesTheListingItWasGiven(t *testing.T) {
	t.Parallel()

	t.Run("malformed output", func(t *testing.T) {
		t.Parallel()

		fix := newSeedFixture(t, eligibleSetup)
		seed := fix.seeder()
		seed.listing = start(t.Context(), func(context.Context) ([]byte, error) { return []byte("garbage"), nil })

		_, err := seed.seed(t.Context(), fix.oid)
		if !errors.Is(err, errMalformed) {
			t.Errorf("seed error = %v, want errMalformed", err)
		}
	})

	t.Run("failure", func(t *testing.T) {
		t.Parallel()

		fix := newSeedFixture(t, eligibleSetup)
		seed := fix.seeder()
		seed.listing = start(t.Context(), func(context.Context) ([]byte, error) { return nil, errScan })

		_, err := seed.seed(t.Context(), fix.oid)
		if !errors.Is(err, errScan) {
			t.Errorf("seed error = %v, want %v", err, errScan)
		}
	})
}

// TestPopulateStopsTheListingOnFailure checks that a populate that fails before
// it seeds stops the listing that create started.
func TestPopulateStopsTheListingOnFailure(t *testing.T) {
	t.Parallel()

	fix := newSeedFixture(t, eligibleSetup)

	var exited atomic.Bool

	seed := fix.seeder()
	seed.listing = slowToStop(t.Context(), &exited)

	var opts addOpts

	_, err := opts.populate(t.Context(), failingGit(), seed)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("populate error = %v, want a missing git", err)
	}

	if !exited.Load() {
		t.Error("populate returned while the listing still ran")
	}
}
