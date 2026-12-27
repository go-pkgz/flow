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
// Processing error detected as return error value from user's handler func. Such error interrupts all other
// running handlers gracefully and won't keep any goroutine running/leaking.
//
// Each Flow object can be executed only once.
//
// Handler has to handle context cancellation as a termination signal.
package flow

import (
	"cmp"
	"context"
	"log"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"
)

// Flow object with list of all runnable functions and common context
type Flow struct {
	group  *errgroup.Group // all handlers runs in this errgroup
	ctx    context.Context // context used for cancellation
	parent context.Context // context set by the user, canceled before ctx

	lastCh chan any       // last channel in flow
	funcs  []func() error // all runnable functions

	fanoutBuffer int               // buffer size for fanout
	copies       []<-chan struct{} // closed when Parallel or FanOut ends copying records to handlers
	stopCopies   []func()          // stop copying to workers without a runnable function, for a failed flow
	activateOnce sync.Once         // prevents multiple activations of flow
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

	result.parent = result.ctx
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
// and then merges their output channels into single out channel (fan-in).
// It can read one record ahead of the workers and lose it if they stop before the end of the input. Parallel nested in
// another Parallel does the same for its own workers. If all workers have a runnable function, a cancellation ends the
// reading of the input, so a source outside the flow has to be canceled too. A stage before Parallel has to send with
// Send or watch the context in another way, otherwise it can block forever, and Wait never returns. If a worker has no
// runnable function, the reading goes on until the input is closed or Wait gets an error.
func (f *Flow) Parallel(concurrent int, handler Handler) Handler {

	if concurrent <= 1 { // not really parallel
		return handler
	}

	return func(ctx context.Context, ch chan any) (chan any, func() error) {
		var in chan any // stays nil if there is no input
		var copied <-chan struct{}
		unread := func(context.Context) error { return nil }
		inCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
		if ch != nil {
			in = make(chan any)
			copied, unread = f.distribute(inCtx, ch, []chan any{in}) // before the workers, a non-async one reads at once
		}

		outChs := make([]chan any, 0, concurrent)
		registered := len(f.funcs)
		for n := range concurrent {
			ctxWithID := context.WithValue(ctx, CidContextKey, n) // put n as id to context for parallel handlers
			out, fn := handler(ctxWithID, in)                     // all parallel handlers read from the same channel
			f.funcs = append(f.funcs, fn)                         // register runnable with flow executor
			outChs = append(outChs, out)
		}
		// a worker without a runnable function, nested ones included, can read in its own goroutine, and the flow doesn't
		// know when it ends. The copying for it goes on until the input is closed or the flow fails
		async := !slices.ContainsFunc(f.funcs[registered:], func(fn func() error) bool { return fn == nil })
		if ch != nil && async {
			cancel, unregister := stop, context.AfterFunc(ctx, stop)
			stop = func() { unregister(); cancel() } // ctx of a wrapper can outlive the flow
			f.copies = append(f.copies, copied)
		}
		if ch != nil && !async {
			f.stopCopies = append(f.stopCopies, func() { stop(); <-copied })
		}

		waitWorkers := f.trackHandlers(f.funcs[registered:])
		mergeCh, mergeFn := f.merge(ctx, outChs)
		return mergeCh, func() error { // will be registered in usual way, as all handlers do
			if async {
				defer stop()
			}
			err := mergeFn()
			done := make(chan struct{})
			go func() {
				waitWorkers() // a worker can keep reading after closing its output
				close(done)
			}()
			select {
			case <-done:
			case <-ctx.Done():
			}
			// if only a wrapper canceled, its error may have to stop the flow before the workers can end.
			// Checked in this order, as a cancellation of the flow gets to its own contexts first
			if ctxErr := ctx.Err(); ctxErr != nil && f.canceled() == nil {
				return cmp.Or(err, ctxErr)
			}
			<-done
			return cmp.Or(err, unread(ctx))
		}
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

		registered := len(f.funcs)
		for i, h := range all {
			inChs[i] = make(chan any, f.fanoutBuffer)
			out, fn := h(context.WithValue(ctx, CidContextKey, i), inChs[i])
			f.funcs = append(f.funcs, fn)
			outChs[i] = out
		}

		// include workers registered by nested handlers such as Parallel
		waitHandlers := f.trackHandlers(f.funcs[registered:])
		copied, unread := f.distribute(ctx, ch, inChs)
		f.copies = append(f.copies, copied)
		mergeCh, mergeFn := f.merge(ctx, outChs)
		return mergeCh, func() error {
			err := mergeFn()
			waitHandlers() // a handler can keep reading after closing its output

			// in this order, as a cancellation of the flow gets to its own contexts first
			ctxErr, flowErr := ctx.Err(), f.canceled()
			if err != nil || flowErr == nil {
				return cmp.Or(err, ctxErr) // the error of a wrapper has to stop the flow
			}
			return unread(ctx)
		}
	}
}

// distribute starts to send the records of src to all inputs and closes them after the last one, then it closes copied.
// unread is for the time after the handlers have ended: if the flow is canceled and they didn't get the whole src,
// it returns the error. The error of the context of the stage comes first, as a wrapper may have timed out before.
func (f *Flow) distribute(ctx context.Context, src chan any, inputs []chan any) (
	copied <-chan struct{}, unread func(stageCtx context.Context) error) {

	done := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		defer close(done)
		result <- f.broadcast(ctx, src, inputs) // before the handlers get to the end of input
		for _, in := range inputs {
			close(in)
		}
	}()

	return done, func(stageCtx context.Context) error {
		flowErr := f.canceled()
		if flowErr == nil || src == nil { // there is nothing to read in the first stage of a flow without Input
			return nil
		}
		select {
		case err := <-result:
			if err == nil && !slices.ContainsFunc(inputs, func(in chan any) bool { return len(in) > 0 }) {
				return nil
			}
		default: // the broadcast is not over
		}
		return cmp.Or(stageCtx.Err(), flowErr) // a handler could take the cancellation for the end of input
	}
}

// trackHandlers wraps the runnable functions in place and returns a wait function.
func (f *Flow) trackHandlers(fns []func() error) func() {
	var running sync.WaitGroup
	for i, fn := range fns {
		if fn == nil {
			continue
		}
		running.Add(1)
		fns[i] = func() error {
			defer running.Done()
			return fn()
		}
	}
	return running.Wait
}

// broadcast sends each record of src to all inputs. Returns an error if the context was canceled before src ended.
func (f *Flow) broadcast(ctx context.Context, src chan any, inputs []chan any) error {
	for {
		select {
		case <-ctx.Done(): // the source may stay open after an error
			return ctx.Err()
		case e, ok := <-src:
			if !ok {
				return cmp.Or(f.canceled(), ctx.Err()) // the previous stage may have closed it because of the cancellation
			}
			for _, in := range inputs {
				if err := Send(ctx, in, e); err != nil {
					return err
				}
			}
		}
	}
}

// canceled returns the error of a canceled flow. The context of the user is canceled before the one derived from it,
// so a source that watches it can close its channel in between.
func (f *Flow) canceled() error {
	return cmp.Or(f.parent.Err(), f.ctx.Err())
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
	err := f.group.Wait()
	if err != nil { // without an error, workers can still read the rest of the input
		for _, stopCopy := range f.stopCopies {
			stopCopy()
		}
	}
	for _, copied := range f.copies {
		<-copied // context is canceled at this point and stops it
	}
	return err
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
		// the handlers may take a cancellation for the end of input. Checked before mergeCh is closed, as its reader
		// may cancel once it has got everything
		return cmp.Or(gr.Wait(), ctx.Err(), f.canceled())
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
	case val, ok := <-ch:
		if !ok {
			return nil, ctx.Err() // may be closed because of the cancellation
		}
		return val, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
