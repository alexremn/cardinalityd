package promapi

import (
	"context"
	"fmt"
	"sync"

	"github.com/alexremn/cardinalityd/internal/source"
)

// A worker sends at most batchSize series, or about maxBatchBytes of label
// text, to the sink goroutine at once; the byte bound keeps a server that
// sends huge label sets from pinning batchSize of them per queued batch.
const (
	batchSize     = 512
	maxBatchBytes = 4 << 20
)

// event carries a worker's output to the goroutine that owns the sink. A
// metric's events arrive in order; the last one has final set.
type event struct {
	series   []source.Series
	final    bool
	index    int // into the targets; set on the final event
	end      *source.MetricEnd
	summary  *source.MetricSummary
	warnings []string
	err      error
}

// strategy analyses one metric. It may hand batches of series to send, which
// reports false once the run is over, and returns the metric's final event.
type strategy func(ctx context.Context, t target, send func(event) bool) event

// runPool analyses the targets with at most concurrency workers, each on one
// metric at a time, so at most concurrency requests are in flight. Only the
// calling goroutine touches sink. Every worker has exited when it returns.
func runPool(ctx context.Context, concurrency int, targets []target, work strategy, sink source.Sink, stats *source.Stats) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	jobs := make(chan int, len(targets))
	for i := range targets {
		jobs <- i
	}
	close(jobs)
	// The bound is the back-pressure: workers wait while the sink is slow.
	events := make(chan event, concurrency)
	for range min(concurrency, len(targets)) {
		wg.Go(func() { worker(ctx, jobs, events, targets, work) })
	}

	c := collector{sink: sink, targets: targets, stats: stats}
	for c.done < len(targets) {
		select {
		case ev := <-events:
			if err := c.handle(&ev); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.result()
}

func worker(ctx context.Context, jobs <-chan int, events chan<- event, targets []target, work strategy) {
	send := func(ev event) bool {
		select {
		case events <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for i := range jobs {
		if ctx.Err() != nil {
			return
		}
		ev := work(ctx, targets[i], send)
		ev.final, ev.index = true, i
		if !send(ev) {
			return
		}
	}
}

// collector applies events to the sink and keeps the failure tally.
type collector struct {
	sink     source.Sink
	targets  []target
	stats    *source.Stats
	done     int
	failed   int
	firstErr error
	firstIdx int
}

// handle delivers one event. Sink errors are returned unchanged.
func (c *collector) handle(ev *event) error {
	for _, s := range ev.series {
		if err := c.sink.Series(s); err != nil {
			return err
		}
	}
	if !ev.final {
		return nil
	}
	c.done++
	name := c.targets[ev.index].name
	for _, w := range ev.warnings {
		c.warn(name, w)
	}
	if ev.err != nil {
		c.warn(name, ev.err.Error())
		c.failed++
		if c.firstErr == nil || ev.index < c.firstIdx {
			c.firstErr, c.firstIdx = ev.err, ev.index
		}
	}
	if ev.end != nil {
		if err := c.sink.EndMetric(*ev.end); err != nil {
			return err
		}
	}
	if ev.summary != nil {
		return c.sink.Summary(*ev.summary)
	}
	return nil
}

// warn records a per-metric warning. The name is bounded as well: with a
// ranking taken from the backend it is server text like any other.
func (c *collector) warn(metric, text string) {
	c.stats.Warnings = append(c.stats.Warnings,
		fmt.Sprintf("metric %q: %s", clip(metric, maxServerText), clip(text, maxErrorText)))
}

// result fails the run only when every metric failed, with the error of the
// first one in selection order.
func (c *collector) result() error {
	if c.failed < len(c.targets) {
		return nil
	}
	return fmt.Errorf("metric %q: %w", clip(c.targets[c.firstIdx].name, maxServerText), boundedError{c.firstErr})
}
