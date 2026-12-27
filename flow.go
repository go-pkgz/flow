// Package flow provides support for very basic FBP / pipelines. Each handler represents async
// stage consuming data from the input channel and publishing results to the output channel.
// Each handler runs in separate goroutines.
//
// User must implement Handler function and add it to the Flow. Each handler usually creates an output channel, reads from
// the input channel, processes data and sends results to the output channel. Processing sequence defined by order of those handlers.
//
// Any Handler can run in multiple concurrent goroutines (workers) by using the Parallel decorator.
//
// FanOut allows to pass multiple handlers in the broadcast mode, i.e., each handler gets every input record.
// Outputs from these handlers merged and combined into a single output channel.
//
// Processing error detected as return error value from user's handler func. Such error cancels the context of all other
// running handlers. A handler that ranges over an open, idle input can keep Wait blocked. FanOut can stay blocked reading
// such an input even after Wait returns. FanOut can also stop reading after a cancellation or a timeout, and a source that
// is still sending can then keep Wait blocked.
//
// Each Flow object can be executed only once.
//
// Handler has to handle context cancellation as a termination signal.
package flow

import (
	"context"
	"log"
	"sync"

	"golang.org/x/sync/errgroup"
)

// Flow object with list of all runnable functions and common context
type Flow struct {
	group *errgroup.Group // all handlers runs in this errgroup
	ctx   context.Context // context used for cancellation

	lastCh chan any       // last channel in flow
	funcs  []func() error // all runnable functions

	fanoutBuffer int       // buffer size for fanout
	activateOnce sync.Once // prevents multiple activations of flow
}

// Handler defines function type used as flow stages, implementations of handler provided by the user.
// Each handler returns the new out(put) channel and runnable fn function.
// fn will be executed in a separate goroutine. fn is thread-safe and may have mutable state. It will live
// all flow lifetime and usually implements read->process->write cycle. If fn returns != nil it indicates
// critical failure and will stop, with canceled context, all handlers in the flow.
type Handler func(ctx context.Context, in chan any) (out chan any, runFn func() error)

// New creates flow object with context and common errgroup. This errgroup used to schedule and cancel all handlers.
// options defines non-default parameters.
func New(options ...Option) *Flow {

	// default flow object parameters
	result := Flow{
		ctx:          context.Background(),
		fanoutBuffer: 1,
	}

	// apply options
	for _, opt := range options {
		opt(&result)
	}

	wg, ctx := errgroup.WithContext(result.ctx)
	result.ctx = context.WithValue(ctx, MetricsContextKey, NewMetrics())
	result.group = wg

	return &result
}

// Add one or more handlers. Each will be linked to the previous one and order of handlers defines sequence of stages in the flow.
// can be called multiple times.
func (f *Flow) Add(handlers ...Handler) *Flow {

	for _, handler := range handlers {
		ch, fn := handler(f.ctx, f.lastCh)
		if ch == nil {
			log.Fatalf("can't register flow handler with nil channel!")
		}
		f.lastCh = ch
		f.funcs = append(f.funcs, fn) // register runnable with flow executor
	}
	return f
}

// Parallel is a decorator, converts & adopts single handler to concurrently executed (parallel) handler.
// First it makes multiple handlers, registers all of them with common input channel as workers
// and then merges their output channels into single out channel (fan-in)
func (f *Flow) Parallel(concurrent int, handler Handler) Handler {

	if concurrent <= 1 { // not really parallel
		return handler
	}

	return func(ctx context.Context, ch chan any) (chan any, func() error) {
		outChs := make([]chan any, 0, concurrent)
		for n := range concurrent {
			ctxWithID := context.WithValue(ctx, CidContextKey, n) // put n as id to context for parallel handlers
			out, fn := handler(ctxWithID, ch)                     // all parallel handlers read from the same lastCh
			f.funcs = append(f.funcs, fn)                         // register runnable with flow executor
			outChs = append(outChs, out)
		}

		return f.merge(ctx, outChs)
	}
}

// FanOut runs all handlers against common input channel and results go to common output channel.
// This will broadcast each record to multiple handlers and each may process it in different way.
func (f *Flow) FanOut(handler Handler, handlers ...Handler) Handler {
	if len(handlers) == 0 {
		return handler
	}

	return func(ctx context.Context, ch chan any) (chan any, func() error) {
		all := append([]Handler{handler}, handlers...) // Parallel invokes this once per worker
		inChs := make([]chan any, len(all))
		outChs := make([]chan any, len(all))

		for i, h := range all {
			inChs[i] = make(chan any, f.fanoutBuffer)
			out, fn := h(context.WithValue(ctx, CidContextKey, i), inChs[i])
			f.funcs = append(f.funcs, fn)
			outChs[i] = out
		}

		go func() {
			defer func() {
				for _, in := range inChs {
					close(in)
				}
			}()

			// a cancellation doesn't stop the wait for the next record, a source sending without the context needs a reader.
			// a failed Send ends the copying and leaves the source without a reader.
			for e := range ch {
				for _, in := range inChs {
					if err := Send(ctx, in, e); err != nil {
						return
					}
				}
			}
		}()

		return f.merge(ctx, outChs)
	}
}

// Go activates flow. Should be called exactly once after all handlers added, next calls ignored.
func (f *Flow) Go() *Flow {
	f.activateOnce.Do(func() {
		for _, fn := range f.funcs {
			if fn != nil { // in rare cases handler may rerun nil fn if nothing runnable (async) needed
				f.group.Go(fn)
			}
		}
	})
	return f
}

// Wait for completion, returns error if any happened in handlers.
func (f *Flow) Wait() error {
	return f.group.Wait()
}

// Channel returns last (final) channel in flow. Usually consumers don't need this channel, but can be used
// to return some final result(s)
func (f *Flow) Channel() chan any {
	return f.lastCh
}

// Metrics returns all user-defined counters from the context.
func (f *Flow) Metrics() *Metrics {
	return f.ctx.Value(MetricsContextKey).(*Metrics)
}

// merge gets multiple channels and fan-in to a single output channel
func (f *Flow) merge(ctx context.Context, chs []chan any) (mergeCh chan any, mergeFn func() error) {

	mergeCh = make(chan any)
	mergeFn = func() error {
		defer close(mergeCh)

		gr, ctxGroup := errgroup.WithContext(ctx)
		for _, ch := range chs {
			gr.Go(func() error {
				for e := range ch {
					if err := Send(ctxGroup, mergeCh, e); err != nil {
						return err
					}
				}
				return nil
			})
		}
		return gr.Wait()
	}
	return mergeCh, mergeFn
}

// CID returns the ID set by the innermost Parallel (worker number) or FanOut (handler index), 0 if there is none.
// Parallel with one worker and FanOut with one handler don't set it.
// The only use for cid is to alo some indication/logging.
func CID(ctx context.Context) int {
	cid, _ := ctx.Value(CidContextKey).(int)
	return cid
}

// Send entry to channel or returns error if context canceled.
// Shortcut for send-or-fail-on-cancel most handlers implement.
func Send(ctx context.Context, ch chan any, e any) error {
	select {
	case ch <- e:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Recv gets entry from the channel or returns error if context canceled.
// Shortcut for read-or-fail-on-cancel most handlers implement.
func Recv(ctx context.Context, ch chan any) (any, error) {
	select {
	case val := <-ch:
		return val, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
