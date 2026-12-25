package server

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

type automationStartup struct {
	notifications, rebalance, autofee startupTask
	// Services whose background loop used to be started only once, in Run,
	// and only when their lazy init had already succeeded.
	channelRanking, channelOpenCandidates, balancedOpen startupTask
	closeManager, nodeRetirement, succession, loopOutBRLN startupTask
}

var errStartupServiceUnavailable = errors.New("service not initialized yet")

// startLate starts the background loop of a lazily initialized service. With
// the application database expected (the notifier exists), a service whose
// init failed at startup is retried until it can be started, exactly once.
// Without a database the old behavior stands: start it only if it is there.
func startLate[T any](s *Server, ctx context.Context, task *startupTask, name string, get func() (*T, string), start func(*T)) {
	begin := func(context.Context) error {
		svc, _ := get()
		if svc == nil {
			return errStartupServiceUnavailable
		}
		start(svc)
		return nil
	}
	if s.notifier == nil {
		_ = begin(ctx)
		return
	}
	task.launch(ctx, s.logger, name, begin)
}

type startupTask struct {
	once    sync.Once
	pending atomic.Bool
}

// Keep the normal startup order on a healthy database. Only failed tasks
// move to a background retry loop. Never run a second copy after success.
func (t *startupTask) launch(ctx context.Context, logger *log.Logger, name string, start func(context.Context) error) {
	t.once.Do(func() {
		t.pending.Store(true)
		if ctx.Err() != nil {
			return
		}
		err := start(ctx)
		if err == nil {
			t.pending.Store(false)
			return
		}
		go func() {
			for delay := 2 * time.Second; ; delay = min(2*delay, time.Minute) {
				// Never print a raw connection error: it can contain a DSN.
				logger.Printf("%s: startup incomplete (%T); retrying in %s", name, err, delay)
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
				if ctx.Err() != nil {
					return
				}
				err = start(ctx)
				if err == nil {
					t.pending.Store(false)
					logger.Printf("%s: background workers recovered", name)
					return
				}
			}
		}()
	})
}

func (s *Server) startupIssues() []healthIssue {
	var issues []healthIssue
	add := func(name string, unavailable bool) {
		if unavailable {
			issues = append(issues, healthIssue{Component: name, Level: "WARN", Message: "Background workers not started"})
		}
	}
	add("notifications", s.notifier == nil || s.startup.notifications.pending.Load())
	add("rebalance", s.rebalance == nil || s.startup.rebalance.pending.Load())
	add("autofee", s.autofee == nil || s.startup.autofee.pending.Load())
	add("channel ranking", s.startup.channelRanking.pending.Load())
	add("channel open candidates", s.startup.channelOpenCandidates.pending.Load())
	add("balanced open", s.startup.balancedOpen.pending.Load())
	add("close manager", s.startup.closeManager.pending.Load())
	add("node retirement", s.startup.nodeRetirement.pending.Load())
	add("succession", s.startup.succession.pending.Load())
	add("loop out brln", s.startup.loopOutBRLN.pending.Load())
	return issues
}
