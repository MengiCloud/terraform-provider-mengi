package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var (
	testRunning = target{name: "running", statuses: map[string]phase{"running": phaseDone, "error": phaseFailed}, gone: phaseFailed}
	testDeleted = target{name: "deleted", statuses: map[string]phase{"error": phaseFailed}, gone: phaseDone}
)

// polls returns an observe func that answers with each observation in turn
// and repeats the last one, and a counter of the polls made.
func polls(seq ...observation) (func(context.Context) (observation, error), *int) {
	n := 0
	return func(context.Context) (observation, error) {
		o := seq[min(n, len(seq)-1)]
		n++
		return o, nil
	}, &n
}

func TestWaitForReachesTarget(t *testing.T) {
	observe, n := polls(observation{status: "pending"}, observation{status: "provisioning"}, observation{status: "running"})
	o, err := waitFor(context.Background(), "deployment d", testRunning, time.Minute, time.Millisecond, observe)
	if err != nil || o.status != "running" || *n != 3 {
		t.Fatalf("got %+v, %v after %d polls; want running after 3", o, err, *n)
	}
}

func TestWaitForFailsWithTheAPIsMessage(t *testing.T) {
	observe, _ := polls(observation{status: "pending"}, observation{status: "error", detail: "ImagePullBackOff"})
	_, err := waitFor(context.Background(), "deployment d", testRunning, time.Minute, time.Millisecond, observe)
	if err == nil || !strings.Contains(err.Error(), "ImagePullBackOff") || !strings.Contains(err.Error(), `"error"`) {
		t.Fatalf("got %v; want an error naming the status and the API's message", err)
	}
}

func TestWaitForGoneMeansDoneOnlyForADelete(t *testing.T) {
	observe, _ := polls(observation{status: "deleting"}, observation{gone: true})
	if _, err := waitFor(context.Background(), "deployment d", testDeleted, time.Minute, time.Millisecond, observe); err != nil {
		t.Fatalf("delete wait: %v", err)
	}
	observe, _ = polls(observation{status: "pending"}, observation{gone: true})
	_, err := waitFor(context.Background(), "deployment d", testRunning, time.Minute, time.Millisecond, observe)
	if err == nil || !strings.Contains(err.Error(), "disappeared") {
		t.Fatalf("create wait on a 404: got %v; want a disappeared error", err)
	}
}

func TestWaitForTimesOut(t *testing.T) {
	observe, n := polls(observation{status: "pending"})
	_, err := waitFor(context.Background(), "deployment d", testRunning, 5*time.Millisecond, time.Millisecond, observe)
	if err == nil || !strings.Contains(err.Error(), `status "pending"`) || *n < 2 {
		t.Fatalf("got %v after %d polls; want a timeout naming the last status", err, *n)
	}
}

func TestWaitForStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	observe, n := polls(observation{status: "pending"})
	_, err := waitFor(ctx, "deployment d", testRunning, time.Minute, time.Hour, observe)
	if !errors.Is(err, context.Canceled) || *n != 1 {
		t.Fatalf("got %v after %d polls; want context.Canceled after 1", err, *n)
	}
}

func TestWaitForReturnsTheObserveError(t *testing.T) {
	boom := errors.New("HTTP 500")
	_, err := waitFor(context.Background(), "deployment d", testRunning, time.Minute, time.Millisecond,
		func(context.Context) (observation, error) { return observation{}, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("got %v; want the observe error", err)
	}
}

// A poll the API could not answer is repeated; the wait ends on the status.
func TestWaitForRepeatsAPollThatMayPass(t *testing.T) {
	n := 0
	observe := func(context.Context) (observation, error) {
		n++
		if n < 3 {
			return observation{}, apiError("read deployment", 503, nil)
		}
		return observation{status: "running"}, nil
	}
	o, err := waitFor(context.Background(), "deployment d", testRunning, time.Minute, time.Millisecond, observe)
	if err != nil || o.status != "running" || n != 3 {
		t.Fatalf("got %+v, %v after %d polls; want running after 3", o, err, n)
	}
}

func TestWaitForGivesUpOnAPollThatKeepsFailing(t *testing.T) {
	unavailable := apiError("read deployment", 503, nil)
	_, err := waitFor(context.Background(), "deployment d", testRunning, 5*time.Millisecond, time.Millisecond,
		func(context.Context) (observation, error) { return observation{}, unavailable })
	if !errors.Is(err, unavailable) || !strings.Contains(err.Error(), "within") {
		t.Fatalf("got %v; want a timeout wrapping the last poll's error", err)
	}
}
