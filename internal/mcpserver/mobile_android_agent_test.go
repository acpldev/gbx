package mcpserver

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// fakeAndroidAgent wires an execAndroidTouchClient to in-memory pipes instead of
// an adb child process: received carries every line the client writes to the
// agent's stdin and replies feeds the agent's stdout line channel.
type fakeAndroidAgent struct {
	client   *execAndroidTouchClient
	received chan string
	replies  chan androidAgentLine
}

func newFakeAndroidAgent(t *testing.T) *fakeAndroidAgent {
	t.Helper()
	pr, pw := io.Pipe()
	received := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			received <- sc.Text()
		}
		close(received)
	}()
	replies := make(chan androidAgentLine, 8)
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	f := &fakeAndroidAgent{
		client: &execAndroidTouchClient{
			sem:      sem,
			stdin:    pw,
			lines:    replies,
			stop:     make(chan struct{}),
			closedCh: make(chan struct{}),
			width:    720,
			height:   1280,
		},
		received: received,
		replies:  replies,
	}
	t.Cleanup(func() {
		_ = f.client.Close()
		_ = pr.Close()
	})
	return f
}

func (f *fakeAndroidAgent) expectLine(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-f.received:
		if got != want {
			t.Fatalf("agent received %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for agent to receive %q", want)
	}
}

type androidCommandResult struct {
	payload string
	err     error
}

func (f *fakeAndroidAgent) commandAsync(ctx context.Context, line string) <-chan androidCommandResult {
	out := make(chan androidCommandResult, 1)
	go func() {
		payload, err := f.client.Command(ctx, line)
		out <- androidCommandResult{payload: payload, err: err}
	}()
	return out
}

func waitAndroidCommandResult(t *testing.T, ch <-chan androidCommandResult, within time.Duration) androidCommandResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(within):
		t.Fatalf("Command did not return within %v", within)
		return androidCommandResult{}
	}
}

func assertAndroidCommandPending(t *testing.T, ch <-chan androidCommandResult) {
	t.Helper()
	select {
	case res := <-ch:
		t.Fatalf("Command returned early: payload=%q err=%v", res.payload, res.err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAndroidTouchClientCommandRoundTrip(t *testing.T) {
	f := newFakeAndroidAgent(t)
	ctx := context.Background()

	res := f.commandAsync(ctx, "  DISPLAY  ")
	f.expectLine(t, "DISPLAY")
	f.replies <- androidAgentLine{text: "OK 1080 2400 1"}
	got := waitAndroidCommandResult(t, res, 2*time.Second)
	if got.err != nil || got.payload != "1080 2400 1" {
		t.Fatalf("DISPLAY = (%q, %v), want (\"1080 2400 1\", nil)", got.payload, got.err)
	}
	if w, h, rot := f.client.DisplayInfo(); w != 1080 || h != 2400 || rot != 1 {
		t.Fatalf("DisplayInfo = %d,%d,%d, want 1080,2400,1", w, h, rot)
	}

	res = f.commandAsync(ctx, "TAP 10 20")
	f.expectLine(t, "TAP 10 20")
	f.replies <- androidAgentLine{text: "ERR SecurityException: Injecting to another application requires INJECT_EVENTS permission"}
	got = waitAndroidCommandResult(t, res, 2*time.Second)
	if got.err == nil || !strings.Contains(got.err.Error(), "INJECT_EVENTS") || !strings.Contains(got.err.Error(), "USB debugging (Security settings)") {
		t.Fatalf("ERR reply not formatted via formatAndroidInjectError: %v", got.err)
	}
	// An ERR reply keeps the session alive.
	res = f.commandAsync(ctx, "PING")
	f.expectLine(t, "PING")
	f.replies <- androidAgentLine{text: "OK PONG"}
	if got = waitAndroidCommandResult(t, res, 2*time.Second); got.err != nil || got.payload != "PONG" {
		t.Fatalf("PING after ERR = (%q, %v)", got.payload, got.err)
	}
}

func TestAndroidTouchClientWaiterReturnsOnContextCancel(t *testing.T) {
	f := newFakeAndroidAgent(t)

	inflight := f.commandAsync(context.Background(), "SWIPE 1 2 3 4 5000")
	f.expectLine(t, "SWIPE 1 2 3 4 5000")

	waitCtx, cancel := context.WithCancel(context.Background())
	waiter := f.commandAsync(waitCtx, "TAP 1 1")
	assertAndroidCommandPending(t, waiter)
	cancel()
	got := waitAndroidCommandResult(t, waiter, time.Second)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("blocked waiter err = %v, want context.Canceled", got.err)
	}

	// The cancelled waiter must neither write to the agent nor tear down the
	// session that the in-flight command still owns.
	select {
	case line := <-f.received:
		t.Fatalf("cancelled waiter wrote %q to the agent", line)
	default:
	}
	assertAndroidCommandPending(t, inflight)
	f.replies <- androidAgentLine{text: "OK"}
	if got = waitAndroidCommandResult(t, inflight, 2*time.Second); got.err != nil {
		t.Fatalf("in-flight command err = %v", got.err)
	}

	// The semaphore slot was released: a later command proceeds normally.
	next := f.commandAsync(context.Background(), "PING")
	f.expectLine(t, "PING")
	f.replies <- androidAgentLine{text: "OK PONG"}
	if got = waitAndroidCommandResult(t, next, 2*time.Second); got.err != nil || got.payload != "PONG" {
		t.Fatalf("PING after cancelled waiter = (%q, %v)", got.payload, got.err)
	}
}

func TestAndroidTouchClientWaiterHonorsDeadline(t *testing.T) {
	f := newFakeAndroidAgent(t)

	inflight := f.commandAsync(context.Background(), "PINCH 1 1 2 2 3 3 4 4 5000")
	f.expectLine(t, "PINCH 1 1 2 2 3 3 4 4 5000")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := f.client.Command(ctx, "KEY 66")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waiter took %v to observe its deadline", elapsed)
	}
	assertAndroidCommandPending(t, inflight)
	f.replies <- androidAgentLine{text: "OK"}
	if got := waitAndroidCommandResult(t, inflight, 2*time.Second); got.err != nil {
		t.Fatalf("in-flight command err = %v", got.err)
	}
}

func TestAndroidTouchClientCloseWakesWaiters(t *testing.T) {
	f := newFakeAndroidAgent(t)

	inflight := f.commandAsync(context.Background(), "TAP 5 5 3000")
	f.expectLine(t, "TAP 5 5 3000")
	waiters := []<-chan androidCommandResult{
		f.commandAsync(context.Background(), "KEY 4"),
		f.commandAsync(context.Background(), "KEY 3"),
	}
	for _, w := range waiters {
		assertAndroidCommandPending(t, w)
	}

	if err := f.client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	f.expectLine(t, "QUIT")

	for i, ch := range append(waiters, inflight) {
		got := waitAndroidCommandResult(t, ch, time.Second)
		if got.err == nil || !strings.Contains(got.err.Error(), "closed") {
			t.Fatalf("result %d after Close: err = %v, want closed error", i, got.err)
		}
	}
	if _, err := f.client.Command(context.Background(), "PING"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Command after Close err = %v, want closed error", err)
	}
	// Close is idempotent.
	if err := f.client.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestAndroidTouchClientInflightCancelClosesSession(t *testing.T) {
	f := newFakeAndroidAgent(t)

	ctx, cancel := context.WithCancel(context.Background())
	inflight := f.commandAsync(ctx, "SWIPE 1 1 9 9 4000")
	f.expectLine(t, "SWIPE 1 1 9 9 4000")
	waiter := f.commandAsync(context.Background(), "PING")
	assertAndroidCommandPending(t, waiter)

	cancel()
	if got := waitAndroidCommandResult(t, inflight, time.Second); !errors.Is(got.err, context.Canceled) {
		t.Fatalf("in-flight err = %v, want context.Canceled", got.err)
	}
	// Abandoning a command mid-response desynchronizes the line protocol, so the
	// session is torn down and queued callers are released with a closed error.
	if got := waitAndroidCommandResult(t, waiter, time.Second); got.err == nil || !strings.Contains(got.err.Error(), "closed") {
		t.Fatalf("waiter err = %v, want closed error", got.err)
	}
}

func TestAndroidTouchClientAgentExitClosesSession(t *testing.T) {
	f := newFakeAndroidAgent(t)

	res := f.commandAsync(context.Background(), "TAP 1 2")
	f.expectLine(t, "TAP 1 2")
	f.replies <- androidAgentLine{err: io.EOF}
	got := waitAndroidCommandResult(t, res, time.Second)
	if !errors.Is(got.err, io.EOF) || !strings.Contains(got.err.Error(), "terminated unexpectedly") {
		t.Fatalf("err = %v, want wrapped io.EOF", got.err)
	}
	if _, err := f.client.Command(context.Background(), "PING"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Command after agent exit err = %v, want closed error", err)
	}
}
