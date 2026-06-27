package integrations

import (
	"context"
	"log"
	"time"
)

// RunScheduler starts every registered module's periodic jobs and blocks until
// ctx is cancelled. Each job runs on its own ticker in its own goroutine; a job
// that errors or panics is logged and the schedule continues (one bad job can't
// take down the others or the server). Jobs are NOT run immediately on start —
// they first fire after one interval — so boot stays fast and side-effecting
// work (e.g. the weekly summarizer, which calls Claude) doesn't run at startup.
func RunScheduler(ctx context.Context, reg *Registry) {
	for _, m := range reg.Modules() {
		sched, ok := m.(Scheduler)
		if !ok {
			continue
		}
		for _, job := range sched.Jobs() {
			if job.Interval <= 0 || job.Run == nil {
				continue
			}
			go runJob(ctx, m.Name(), job)
		}
	}
	<-ctx.Done()
}

func runJob(ctx context.Context, module string, job ScheduledJob) {
	ticker := time.NewTicker(job.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fire(ctx, module, job)
		}
	}
}

func fire(ctx context.Context, module string, job ScheduledJob) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("scheduler: job %q/%q panicked: %v", module, job.Name, rec)
		}
	}()
	if err := job.Run(ctx); err != nil {
		log.Printf("scheduler: job %q/%q error: %v", module, job.Name, err)
	}
}
