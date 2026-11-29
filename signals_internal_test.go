//go:build !windows

package main

import (
	"syscall"
	"testing"
	"time"
)

// TestArmCleanupSignals covers all outcomes in one test: a signal that the
// process sends itself reaches every armed watcher, so two tests that run in
// parallel would see each other's.
func TestArmCleanupSignals(t *testing.T) {
	t.Parallel()

	signalsStayCaughtAfterDisarm(t)
	signalCancelsTheContext(t)
	repeatedSignalCancelsOnlyRepeated(t)
	repeatedSignalAfterDisarmIsDropped(t)
}

func signalSelf(t *testing.T, sig syscall.Signal) {
	t.Helper()

	err := syscall.Kill(syscall.Getpid(), sig)
	if err != nil {
		t.Fatal(err)
	}
}

func signalsStayCaughtAfterDisarm(t *testing.T) {
	t.Helper()

	ctx, _, disarm, release := armCleanupSignals()

	if ctx.Err() != nil {
		t.Fatalf("context canceled before any signal: %v", ctx.Err())
	}

	sig, signalled := disarm()
	if signalled {
		t.Errorf("disarm without a signal reported %v", sig)
	}

	// After disarm, signals are still caught: this one must not end the test
	// binary. release reports it.
	signalSelf(t, syscall.SIGTERM)
	time.Sleep(100 * time.Millisecond)

	sig, signalled = release()
	if !signalled || sig != syscall.SIGTERM {
		t.Errorf("release = %v, %v; want %v, true", sig, signalled, syscall.SIGTERM)
	}

	if ctx.Err() == nil {
		t.Error("release left the context running")
	}
}

func signalCancelsTheContext(t *testing.T) {
	t.Helper()

	ctx, _, disarm, release := armCleanupSignals()

	signalSelf(t, syscall.SIGTERM)

	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("SIGTERM did not cancel the context")
	}

	if got := cancelSignal(ctx); got != syscall.SIGTERM {
		t.Errorf("cancelSignal = %v, want %v", got, syscall.SIGTERM)
	}

	sig, signalled := disarm()
	if !signalled || sig != syscall.SIGTERM {
		t.Errorf("disarm = %v, %v; want %v, true", sig, signalled, syscall.SIGTERM)
	}

	release()
}

// waitDone fails the test if done isn't closed in time.
func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not cancel its context", what)
	}
}

func repeatedSignalCancelsOnlyRepeated(t *testing.T) {
	t.Helper()

	ctx, repeated, disarm, release := armCleanupSignals()

	signalSelf(t, syscall.SIGTERM)
	waitDone(t, ctx.Done(), "the first signal")

	time.Sleep(100 * time.Millisecond)

	if repeated.Err() != nil {
		t.Errorf("the first signal canceled the repeated context: %v", repeated.Err())
	}

	signalSelf(t, syscall.SIGINT)
	waitDone(t, repeated.Done(), "the repeated signal")

	if got := cancelSignal(repeated); got != syscall.SIGINT {
		t.Errorf("repeated cancelSignal = %v, want %v", got, syscall.SIGINT)
	}

	if got := cancelSignal(ctx); got != syscall.SIGTERM {
		t.Errorf("cancelSignal = %v, want the first signal, %v", got, syscall.SIGTERM)
	}

	sig, signalled := disarm()
	if !signalled || sig != syscall.SIGTERM {
		t.Errorf("disarm = %v, %v; want %v, true", sig, signalled, syscall.SIGTERM)
	}

	release()
}

func repeatedSignalAfterDisarmIsDropped(t *testing.T) {
	t.Helper()

	ctx, repeated, disarm, release := armCleanupSignals()

	signalSelf(t, syscall.SIGTERM)
	waitDone(t, ctx.Done(), "the first signal")

	disarm()
	signalSelf(t, syscall.SIGINT)
	time.Sleep(100 * time.Millisecond)

	if repeated.Err() != nil {
		t.Errorf("a signal after disarm canceled the repeated context: %v", repeated.Err())
	}

	sig, signalled := release()
	if !signalled || sig != syscall.SIGTERM {
		t.Errorf("release = %v, %v; want the first signal, %v, true", sig, signalled, syscall.SIGTERM)
	}
}
