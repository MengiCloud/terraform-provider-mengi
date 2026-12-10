package provider

import (
	"context"
	"fmt"
	"time"
)

// Asynchronous resources (a deployment rolling out, a delete the worker
// finishes) are waited for by polling their status. A target names the
// state a wait is after and says, for every status the API reports, whether
// that state was reached, can no longer be reached, or may still come.

type phase int

const (
	phaseWaiting phase = iota // poll again
	phaseDone                 // the target state is reached
	phaseFailed               // the target state will not be reached
)

// observation is one poll of a resource.
type observation struct {
	status string // as the API reports it; empty when gone
	gone   bool   // the API answered 404
	detail string // the API's error message, if any
}

type target struct {
	name     string           // what the wait is for, in messages
	statuses map[string]phase // a status left out keeps the wait going
	gone     phase            // what a 404 means
}

func (t target) phaseOf(o observation) phase {
	if o.gone {
		return t.gone
	}
	return t.statuses[o.status]
}

const (
	pollInterval  = 2 * time.Second
	createTimeout = 30 * time.Minute
	deleteTimeout = 20 * time.Minute
)

// waitFor polls observe until t is reached, cannot be reached, timeout passes
// or ctx ends, and returns the last observation. A poll that fails in a way
// that may pass (see retryable) is repeated: one lost answer must not fail an
// apply, or make a create that is going fine delete what it created.
func waitFor(ctx context.Context, what string, t target, timeout, interval time.Duration,
	observe func(context.Context) (observation, error)) (observation, error) {
	deadline := time.Now().Add(timeout)
	var last observation
	for {
		o, err := observe(ctx)
		if err != nil && !retryable(err) {
			return last, err
		}
		if err == nil {
			last = o
			switch t.phaseOf(o) {
			case phaseDone:
				return o, nil
			case phaseFailed:
				return o, failure(what, t, o)
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return last, fmt.Errorf("%s did not become %s within %s: %w", what, t.name, timeout, err)
			}
			return last, fmt.Errorf("%s did not become %s within %s (status %q)", what, t.name, timeout, last.status)
		}
		select {
		case <-ctx.Done():
			return last, fmt.Errorf("stopped waiting for %s to become %s: %w", what, t.name, ctx.Err())
		case <-time.After(interval):
		}
	}
}

func failure(what string, t target, o observation) error {
	if o.gone {
		return fmt.Errorf("%s disappeared while waiting for it to become %s", what, t.name)
	}
	if o.detail != "" {
		return fmt.Errorf("%s did not become %s: status %q: %s", what, t.name, o.status, o.detail)
	}
	return fmt.Errorf("%s did not become %s: status %q", what, t.name, o.status)
}
