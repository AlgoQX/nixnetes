//go:build linux

package cluster

import (
	"context"
	"errors"
	"time"
)

// These fixed stages do not disclose arbitrary kubectl responses or credentials.
// A failed API command is inconclusive, not a proof of an unhealthy cluster.
type statusStage string

const (
	statusReady      statusStage = "verified"
	statusDeadline   statusStage = "indeterminate: canceled or deadline before probe"
	statusAPIPort    statusStage = "not ready: API loopback listener absent"
	statusDemoPort   statusStage = "not ready: Hello loopback listener absent"
	statusKubeconfig statusStage = "indeterminate: private kubeconfig availability"
	statusAPI        statusStage = "indeterminate: API readyz"
	statusNodes      statusStage = "indeterminate: node readiness"
	statusRollout    statusStage = "indeterminate: Hello rollout"
	statusPersistent statusStage = "indeterminate: persistent readiness"
	statusHello      statusStage = "indeterminate: Hello HTTP verification"
	statusGeneration statusStage = "indeterminate: final generation verification"
	statusListeners  statusStage = "listener validation"
)

// inspectRunningStatus does not modify lifecycle state, stop a generation or
// establish readiness from cached success. Retry only inconclusive observations
// within the caller's existing budget. Each retry must reprove the recorded
// generation before running another probe; a final proof remains mandatory.
// The production probe retains the established validated private kubeconfig
// refresh; no additional credential authority or fallback is introduced.
func inspectRunningStatus(ctx context.Context, api, demo int,
	listener func(int) (bool, error),
	probe func(context.Context, func(statusStage)) (bool, error),
	hello func(context.Context, int) bool,
	verify func(context.Context) error,
	interval time.Duration,
) (statusStage, error) {
	stage := statusDeadline
	for !contextExpired(ctx) {
		// No retries after an exact-generation/cap refusal.
		if err := verify(ctx); err != nil {
			if contextExpired(ctx) && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				return statusGeneration, nil
			}
			return statusGeneration, err
		}
		a, err := listener(api)
		if err != nil {
			return statusListeners, err
		}
		d, err := listener(demo)
		if err != nil {
			return statusListeners, err
		}
		if !a {
			return statusAPIPort, nil
		}
		if !d {
			return statusDemoPort, nil
		}
		stage = statusKubeconfig
		ok, err := probe(ctx, func(s statusStage) { stage = s })
		if err != nil {
			return stage, err
		}
		if ok && !contextExpired(ctx) {
			stage = statusHello
			if hello(ctx, demo) && !contextExpired(ctx) {
				if err := verify(ctx); err != nil {
					if contextExpired(ctx) && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
						return statusGeneration, nil
					}
					return statusGeneration, err
				}
				if !contextExpired(ctx) {
					return statusReady, nil
				}
				stage = statusGeneration
			}
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return stage, nil
		case <-timer.C:
		}
	}
	return stage, nil
}
