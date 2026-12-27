package flow

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlowWithAdd(t *testing.T) {

	f := New()

	f.Add(
		seedHandler,
		multiplierHandler(5, 0),
		multiplierHandler(3, 0),
		f.Parallel(10, multiplierHandler(2, 0)),
		collectorHandler,
	)
	log.Printf("funcs = %d", len(f.funcs))
	f.Go()

	e := f.Wait()
	assert.Nil(t, e)

	expected := ((100 - 1 + 1) * (1 + 100) / 2) * 5 * 3 * 2 // 151500
	sum := <-f.Channel()
	assert.Equal(t, expected, sum.(int))

	assert.Equal(t, 3*100, f.Metrics().Get("iters"))
	t.Log(f.Metrics())
}

func TestFlowFailed(t *testing.T) {
	f := New()

	f.Add(
		seedHandler,
		multiplierHandler(5, 0),
		multiplierHandler(3, 200),
		f.Parallel(10, multiplierHandler(2, 0)),
		collectorHandler,
	).Go()

	e := f.Wait()
	assert.EqualError(t, e, "oh my, failed")

	sum := <-f.Channel()
	assert.True(t, sum.(int) < 151500, "partial sum")
}

func TestFlowWithFanOut(t *testing.T) {

	f := New()

	f.Add(
		func(ctx context.Context, ch chan any) (chan any, func() error) {
			inp := make(chan any, 100)
			for i := 1; i <= 100; i++ {
				inp <- 1
			}
			close(inp)
			return inp, nil
		},
		f.FanOut(multiplierHandler(5, 0), multiplierHandler(2, 0), multiplierHandler(3, 0)),
		collectorHandler,
	)
	log.Printf("funcs = %d", len(f.funcs))
	f.Go()

	e := f.Wait()
	assert.Nil(t, e)

	sum := <-f.Channel()
	assert.Equal(t, 500+200+300, sum.(int))

	assert.Equal(t, 100*3, f.Metrics().Get("iters"))
	t.Log(f.Metrics())
}

func TestFlowWithFanOutAndParallel(t *testing.T) {

	f := New(FanOutSize(10))

	f.Add(
		func(ctx context.Context, ch chan any) (chan any, func() error) {
			inp := make(chan any, 100)
			for i := 1; i <= 100; i++ {
				inp <- 1
			}
			close(inp)
			return inp, nil
		},
		f.FanOut(
			f.Parallel(5, multiplierHandler(2, 0)),
			f.Parallel(2, multiplierHandler(3, 0)),
		),
		collectorHandler,
	)
	log.Printf("funcs = %d", len(f.funcs))
	f.Go()

	e := f.Wait()
	assert.Nil(t, e)

	sum := <-f.Channel()
	assert.Equal(t, 200+300, sum.(int))

	assert.Equal(t, 100*2, f.Metrics().Get("iters"))
	t.Log(f.Metrics())
}

func TestFlowParallelFanOut(t *testing.T) {
	var lock sync.Mutex
	received := map[string]int{} // number of deliveries by handler and record
	counter := func(name string) Handler {
		return func(ctx context.Context, in chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				for e := range in {
					lock.Lock()
					received[fmt.Sprintf("%s %v", name, e)]++
					lock.Unlock()
					if err := Send(ctx, out, e); err != nil {
						return err
					}
				}
				return nil
			}
		}
	}

	f := New()
	f.Add(seedHandler, f.Parallel(4, f.FanOut(counter("a"), counter("b"))), collectorHandler)
	f.Go()
	require.NoError(t, f.Wait())
	assert.Equal(t, 5050*2, <-f.Channel())
	assert.Len(t, received, 100*2)
	for k, n := range received {
		assert.Equal(t, 1, n, "deliveries of %q", k)
	}
}

func TestFlowFanOutStops(t *testing.T) {
	// the usual handler, a closed input is the end of data for it
	passthrough := func(ctx context.Context, in chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			for e := range in {
				if err := Send(ctx, out, e); err != nil {
					return err
				}
			}
			return nil
		}
	}

	// closes its output at the start and counts the records
	var received atomic.Int32
	sink := func(_ context.Context, in chan any) (chan any, func() error) {
		out := make(chan any)
		close(out)
		return out, func() error {
			for range in {
				received.Add(1)
			}
			return nil
		}
	}

	withTimeout := func(d time.Duration, h Handler) Handler {
		return func(ctx context.Context, in chan any) (chan any, func() error) {
			ctx, cancel := context.WithTimeout(ctx, d)
			out, fn := h(ctx, in)
			return out, func() error {
				defer cancel()
				return fn()
			}
		}
	}

	t.Run("after an error of a handler", func(t *testing.T) {
		var handlerInput chan any
		f := New(Input(make(chan any))) // input stays open
		f.Add(f.FanOut(
			func(context.Context, chan any) (chan any, func() error) {
				out := make(chan any)
				return out, func() error {
					defer close(out)
					return errors.New("failed")
				}
			},
			func(ctx context.Context, in chan any) (chan any, func() error) {
				handlerInput = in
				return passthrough(ctx, in)
			},
		))
		f.Go()
		require.EqualError(t, f.Wait(), "failed")
		requireClosed(t, handlerInput)
	})

	t.Run("after a cancellation, reported by Wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		f := New(Context(ctx), Input(make(chan any)))
		f.Add(f.FanOut(passthrough, passthrough))
		f.Go()
		cancel()
		require.ErrorIs(t, f.Wait(), context.Canceled)
	})

	t.Run("after a cancellation, with the outputs closed early", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		f := New(Context(ctx), Input(make(chan any)))
		f.Add(f.FanOut(sink, sink))
		f.Go()
		time.Sleep(10 * time.Millisecond) // merged output is closed
		cancel()
		require.ErrorIs(t, f.Wait(), context.Canceled)
	})

	t.Run("after a cancellation, with handlers that return no error for it", func(t *testing.T) {
		untilDone := func(ctx context.Context, _ chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				<-ctx.Done()
				return nil
			}
		}
		for range 1000 { // the handlers can finish before or after the copying of the input
			ctx, cancel := context.WithCancel(context.Background())
			f := New(Context(ctx), Input(make(chan any)))
			f.Add(f.FanOut(untilDone, untilDone))
			f.Go()
			cancel()
			require.ErrorIs(t, f.Wait(), context.Canceled)
		}
	})

	t.Run("after a cancellation, not before the handlers", func(t *testing.T) {
		var sending sync.WaitGroup
		sending.Add(2)
		var finished atomic.Int32
		slow := func(ctx context.Context, _ chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				out <- 1 // taken by the merge, which then waits for a reader
				sending.Done()
				<-ctx.Done()
				time.Sleep(20 * time.Millisecond)
				finished.Add(1)
				return nil
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f := New(Context(ctx), Input(make(chan any)))
		var finishedBefore int32 // number of handlers finished before the function of FanOut
		f.Add(func(ctx context.Context, in chan any) (chan any, func() error) {
			out, fn := f.FanOut(slow, slow)(ctx, in)
			return out, func() error {
				err := fn()
				finishedBefore = finished.Load()
				return err
			}
		})
		f.Go()
		sending.Wait()
		cancel()
		require.ErrorIs(t, f.Wait(), context.Canceled)
		assert.Equal(t, int32(2), finishedBefore)
	})

	t.Run("after a timeout of a wrapping handler", func(t *testing.T) {
		f := New(Input(make(chan any)))
		f.Add(withTimeout(10*time.Millisecond, f.FanOut(passthrough, passthrough)))
		f.Go()
		require.ErrorIs(t, f.Wait(), context.DeadlineExceeded)
	})

	t.Run("after a timeout of a wrapping handler, with the outputs closed early", func(t *testing.T) {
		f := New(Input(make(chan any)))
		f.Add(withTimeout(10*time.Millisecond, f.FanOut(sink, sink)))
		f.Go()
		require.ErrorIs(t, f.Wait(), context.DeadlineExceeded)
	})

	t.Run("not before the end of input, with the outputs closed early", func(t *testing.T) {
		received.Store(0)
		in := make(chan any, 100)
		for i := range cap(in) {
			in <- i
		}
		close(in)
		f := New(Input(in))
		f.Add(withTimeout(time.Minute, f.FanOut(sink, sink)))
		f.Go()
		require.NoError(t, f.Wait())
		assert.Equal(t, int32(200), received.Load())
	})

	t.Run("after a nested Parallel worker finishes with its output already closed", func(t *testing.T) {
		release, finished := make(chan struct{}), make(chan any)
		worker := func(ctx context.Context, _ chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				close(out)
				if CID(ctx) == 1 {
					<-release
					close(finished)
				}
				return nil
			}
		}

		in := make(chan any)
		close(in)
		f := New()
		out, run := f.FanOut(f.Parallel(2, worker), passthrough)(f.ctx, in)
		f.Go()
		go func() {
			select {
			case <-out: // the merge is done, the nested worker can finish
			case <-time.After(5 * time.Second):
				t.Error("merged output is still open")
			}
			time.Sleep(20 * time.Millisecond) // run returns in this time if it does not wait for the worker
			close(release)
		}()

		err := run()
		requireClosed(t, finished) // check FanOut itself before Wait joins all workers
		require.NoError(t, err)
		require.NoError(t, f.Wait())
	})

	t.Run("after all handlers have finished early", func(t *testing.T) {
		var handlerInput chan any
		done := func(_ context.Context, in chan any) (chan any, func() error) {
			handlerInput = in
			out := make(chan any)
			return out, func() error {
				close(out)
				return nil
			}
		}
		f := New(Input(make(chan any)))
		f.Add(withTimeout(time.Minute, f.FanOut(done, done)))
		f.Go()
		require.NoError(t, f.Wait())
		requireClosed(t, handlerInput)
	})
}

// requireClosed checks that the channel is closed already
func requireClosed(t *testing.T, ch chan any) {
	t.Helper()
	select {
	case _, ok := <-ch:
		require.False(t, ok)
	default:
		t.Fatal("channel is open")
	}
}

func TestFlowWithInputAndSecondFlow(t *testing.T) {

	inp := make(chan any, 100)
	for i := 1; i <= 100; i++ {
		inp <- 1
	}
	close(inp)

	f1 := New(Input(inp))
	f1.Add(multiplierHandler(2, 0))
	f1.Go()

	f2 := New(Input(f1.Channel()))
	f2.Add(multiplierHandler(3, 0), collectorHandler)
	f2.Go()

	e1 := f1.Wait()
	assert.Nil(t, e1)

	e2 := f2.Wait()
	assert.Nil(t, e2)

	sum := <-f2.Channel()
	assert.Equal(t, 100*2*3, sum.(int))

	assert.Equal(t, 100, f1.Metrics().Get("iters"))
	assert.Equal(t, 100, f2.Metrics().Get("iters"))
}

func TestFlowWithTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	const workers = 40
	var processed atomic.Int64
	proceed := make(chan struct{}, workers) // releases as many inputs as there are workers and no more

	slowHandler := func(ctx context.Context, ch chan any) (chan any, func() error) {
		resCh := make(chan any)
		resFn := func() error {
			defer close(resCh)
			for inp := range ch {

				// slow operation, released by the test rather than by the clock
				select {
				case <-ctx.Done():
					log.Printf("error %s, [%02d]", ctx.Err(), CID(ctx))
					return ctx.Err()
				case <-proceed:
				}

				processed.Add(1)
				if err := Send(ctx, resCh, inp); err != nil {
					return err
				}
			}
			return nil
		}
		return resCh, resFn
	}

	for range workers {
		proceed <- struct{}{}
	}

	f := New(Context(ctx))
	f.Add(
		seedHandler,
		f.Parallel(workers, slowHandler),
		collectorHandler,
	)

	assert.EqualError(t, f.Go().Wait(), "context deadline exceeded")
	// the deadline aborts the flow, the 100 seeded inputs are never drained
	assert.True(t, processed.Load() <= workers, "processed %d", processed.Load())
}

func TestFlowParallelWaitsForWorkers(t *testing.T) {
	release, returned := make(chan struct{}), make(chan struct{})
	var finished atomic.Int32
	worker := func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			close(out) // the worker goes on after closing its output
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				finished.Add(1)
				return nil
			}
		}
	}

	f := New(Input(make(chan any)))
	f.Add(func(ctx context.Context, in chan any) (chan any, func() error) {
		ctx, cancel := context.WithCancel(ctx)
		out, fn := f.Parallel(4, worker)(ctx, in)
		return out, func() error {
			defer cancel()
			defer close(returned)
			return fn()
		}
	})
	f.Go()
	_, ok := <-f.Channel()
	require.False(t, ok, "the output doesn't wait for the workers")
	select {
	case <-returned:
		t.Error("the function of Parallel returned before its workers")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	require.NoError(t, f.Wait())
	assert.Equal(t, int32(4), finished.Load())
}

func TestFlowParallelCanceledWaitsForWorkers(t *testing.T) {
	var sending sync.WaitGroup
	sending.Add(2)
	var finished atomic.Int32
	worker := func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			out <- 1 // taken by the merge, which then waits for a reader
			sending.Done()
			<-ctx.Done()
			time.Sleep(20 * time.Millisecond)
			finished.Add(1)
			return nil
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := New(Context(ctx), Input(make(chan any)))
	var finishedBefore int32 // number of workers finished before the function of Parallel
	f.Add(func(ctx context.Context, in chan any) (chan any, func() error) {
		out, fn := f.Parallel(2, worker)(ctx, in)
		return out, func() error {
			err := fn()
			finishedBefore = finished.Load()
			return err
		}
	})
	f.Go()
	sending.Wait()
	cancel()
	require.ErrorIs(t, f.Wait(), context.Canceled)
	assert.Equal(t, int32(2), finishedBefore)
}

func TestFlowParallelTimeoutOfWrapper(t *testing.T) {
	tests := []struct {
		name   string
		worker func(ctx context.Context, in, out chan any, sourceEnded <-chan struct{})
	}{
		{name: "with records waiting for the next stage", worker: func(_ context.Context, in, out chan any, _ <-chan struct{}) {
			out <- 1 // taken by the merge, which then waits for a reader
			<-in     // closed after the timeout
			close(out)
		}},
		{name: "with workers that return no error for it", worker: func(ctx context.Context, _, out chan any, _ <-chan struct{}) {
			<-ctx.Done()
			close(out)
		}},
		{name: "before the outputs are closed", worker: func(ctx context.Context, _, out chan any, sourceEnded <-chan struct{}) {
			if CID(ctx) == 0 {
				<-ctx.Done()
				close(out)
				return
			}
			close(out)
			<-sourceEnded
		}},
		{name: "with workers that watch only their input", worker: func(_ context.Context, in, out chan any, _ <-chan struct{}) {
			defer close(out)
			for e := range in {
				out <- e
			}
		}},
		{name: "with workers that send a last record without the context", worker: func(_ context.Context, in, out chan any, _ <-chan struct{}) {
			defer close(out)
			for range in {
				t.Error("unexpected record")
			}
			out <- "total"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceEnded := make(chan struct{})
			source := func(ctx context.Context, _ chan any) (chan any, func() error) {
				out := make(chan any)
				return out, func() error {
					defer close(sourceEnded)
					defer close(out)
					<-ctx.Done() // ends only when the flow is canceled
					return ctx.Err()
				}
			}
			f := New()
			f.Add(source, func(ctx context.Context, in chan any) (chan any, func() error) {
				ctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
				out, fn := f.Parallel(2, func(ctx context.Context, in chan any) (chan any, func() error) {
					out := make(chan any)
					return out, func() error {
						tt.worker(ctx, in, out, sourceEnded)
						return nil
					}
				})(ctx, in)
				return out, func() error {
					defer cancel()
					return fn()
				}
			})
			f.Go()
			done := make(chan error, 1)
			go func() { done <- f.Wait() }()
			select {
			case err := <-done:
				require.Equal(t, context.DeadlineExceeded, err)
			case <-time.After(5 * time.Second):
				t.Fatal("the timeout didn't stop the flow")
			}
		})
	}
}

func TestFlowCanceledAfterLastRecord(t *testing.T) {
	source := func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			for i := range 10 {
				if err := Send(ctx, out, i); err != nil {
					return err
				}
			}
			return nil
		}
	}
	tests := []struct {
		name   string
		copies int // of each record
		add    func(f *Flow, h Handler) Handler
	}{
		{name: "Parallel", copies: 1, add: func(f *Flow, h Handler) Handler { return f.Parallel(2, h) }},
		{name: "FanOut", copies: 2, add: func(f *Flow, h Handler) Handler { return f.FanOut(h, h) }},
		{name: "FanOut of Parallel", copies: 2, add: func(f *Flow, h Handler) Handler { return f.FanOut(f.Parallel(2, h), h) }},
		{name: "Parallel of FanOut", copies: 2, add: func(f *Flow, h Handler) Handler { return f.Parallel(2, f.FanOut(h, h)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := New(Context(ctx))
			f.Add(source, tt.add(f, func(ctx context.Context, in chan any) (chan any, func() error) {
				out := make(chan any)
				return out, func() error {
					for e := range in {
						if err := Send(ctx, out, e); err != nil {
							return err
						}
					}
					close(out)
					<-ctx.Done() // still running when the reader cancels
					return nil
				}
			}))
			f.Go()
			received := map[any]int{}
			for e := range f.Channel() {
				received[e]++
			}
			cancel()
			require.NoError(t, f.Wait())
			assert.Len(t, received, 10)
			for e, n := range received {
				assert.Equal(t, tt.copies, n, "record %v", e)
			}
		})
	}
}

func TestFlowParallelCanceledBeforeOutputsClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := New(Context(ctx))
	f.Add(f.Parallel(2, func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			<-ctx.Done()
			return nil
		}
	}))
	f.Go()
	cancel()
	require.Equal(t, context.Canceled, f.Wait())
}

func TestFlowParallelCancellationOfWrapperAfterOutputsClose(t *testing.T) {
	sourceEnded, outputsClosed := make(chan struct{}), make(chan struct{})
	f := New()
	f.Add(func(ctx context.Context, _ chan any) (chan any, func() error) {
		return make(chan any), func() error {
			defer close(sourceEnded)
			<-ctx.Done() // ends only when the flow is canceled
			return nil
		}
	}, func(ctx context.Context, in chan any) (chan any, func() error) {
		ctx, cancel := context.WithCancel(ctx)
		go func() {
			<-outputsClosed
			cancel()
		}()
		return f.Parallel(2, func(context.Context, chan any) (chan any, func() error) {
			out := make(chan any)
			close(out)
			return out, func() error {
				<-sourceEnded
				return nil
			}
		})(ctx, in)
	}).Go()
	_, ok := <-f.Channel()
	require.False(t, ok)
	close(outputsClosed)
	done := make(chan error, 1)
	go func() { done <- f.Wait() }()
	select {
	case err := <-done:
		require.Equal(t, context.Canceled, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the cancellation of the wrapper didn't stop the flow")
	}
}

func TestFlowCanceledAfterTimeoutOfWrapper(t *testing.T) {
	for name, stage := range map[string]func(f *Flow, h Handler) Handler{
		"Parallel": func(f *Flow, h Handler) Handler { return f.Parallel(2, h) },
		"FanOut":   func(f *Flow, h Handler) Handler { return f.FanOut(h, h) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			release := make(chan struct{})
			f := New(Context(ctx), Input(make(chan any)))
			f.Add(func(ctx context.Context, in chan any) (chan any, func() error) {
				ctx, cancelWrapper := context.WithTimeout(ctx, 0)
				out, fn := stage(f, func(context.Context, chan any) (chan any, func() error) {
					out := make(chan any)
					return out, func() error {
						<-release
						close(out)
						return nil
					}
				})(ctx, in)
				return out, func() error {
					defer cancelWrapper()
					return fn()
				}
			}).Go()
			cancel()
			close(release)
			require.Equal(t, context.DeadlineExceeded, f.Wait())
		})
	}
}

// timedOutCtx reports its cancellation as a timeout, for a timeout at a given moment.
type timedOutCtx struct{ context.Context }

func (c timedOutCtx) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

func TestFlowFanOutCanceledAfterTimeoutOfWrapperWithClosedOutputs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	wrapperCtx, timeout := context.WithCancel(context.Background())
	release := make(chan struct{})
	handler := func(context.Context, chan any) (chan any, func() error) {
		out := make(chan any)
		close(out)
		return out, func() error {
			<-release
			return nil
		}
	}
	f := New(Context(ctx), Input(make(chan any)))
	f.Add(func(_ context.Context, in chan any) (chan any, func() error) {
		return f.FanOut(handler, handler)(timedOutCtx{wrapperCtx}, in)
	}).Go()
	_, ok := <-f.Channel()
	require.False(t, ok)
	timeout()
	cancel()
	close(release)
	require.Equal(t, context.DeadlineExceeded, f.Wait())
}

func TestFlowParallelCanceledWithUnreadInput(t *testing.T) {
	record := make(chan any, 1)
	record <- 1
	closed := make(chan any)
	close(closed)
	tests := []struct {
		name  string
		input chan any
		err   error
	}{
		{name: "record left", input: record, err: context.Canceled},
		{name: "open and idle", input: make(chan any), err: context.Canceled},
		{name: "read to its end", input: closed},
		{name: "no input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := New(Context(ctx), Input(tt.input))
			f.Add(f.Parallel(2, func(ctx context.Context, in chan any) (chan any, func() error) {
				require.Equal(t, tt.input == nil, in == nil)
				out := make(chan any)
				close(out)
				return out, func() error {
					<-ctx.Done()
					return nil
				}
			}))
			f.Go()
			_, ok := <-f.Channel()
			require.False(t, ok)
			if tt.input == closed {
				<-f.copies[0]
			}
			cancel()
			require.Equal(t, tt.err, f.Wait())
		})
	}
}

func TestFlowParallelInputClosedOnCancel(t *testing.T) {
	sink := func(_ context.Context, in chan any) (chan any, func() error) {
		out := make(chan any)
		close(out)
		return out, func() error {
			for range in {
			}
			return nil
		}
	}
	t.Run("by a source outside the flow", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		in := make(chan any)
		f := New(Context(ctx), Input(in))
		f.Add(f.Parallel(2, sink)).Go()
		in <- 1
		_, ok := <-f.Channel()
		require.False(t, ok)
		go func() {
			defer close(in)
			<-f.ctx.Done()
		}()
		cancel()
		require.Equal(t, context.Canceled, f.Wait())
	})
	t.Run("by a stage that returns no error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		f := New(Context(ctx), Input(make(chan any)))
		f.Add(func(ctx context.Context, _ chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				<-ctx.Done()
				return nil
			}
		}, f.Parallel(2, sink)).Go()
		_, ok := <-f.Channel()
		require.False(t, ok)
		cancel()
		require.Equal(t, context.Canceled, f.Wait())
	})
	t.Run("by a timeout of the flow", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		f := New(Context(ctx), Input(make(chan any)))
		f.Add(f.Parallel(2, sink)).Go()
		require.Equal(t, context.DeadlineExceeded, f.Wait())
	})
}

func TestFlowInputClosedBeforeCancellationReachesFlow(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, stage := range map[string]func(f *Flow, h Handler) Handler{
		"Parallel": func(f *Flow, h Handler) Handler { return f.Parallel(2, h) },
		"FanOut":   func(f *Flow, h Handler) Handler { return f.FanOut(h, h) },
	} {
		t.Run(name, func(t *testing.T) {
			in := make(chan any)
			f := New(Input(in))
			f.Add(stage(f, func(_ context.Context, in chan any) (chan any, func() error) {
				out := make(chan any)
				close(out)
				return out, func() error {
					for range in {
					}
					return nil
				}
			})).Go()
			_, ok := <-f.Channel()
			require.False(t, ok)
			f.parent = canceled // f.ctx is canceled after it
			close(in)
			require.Equal(t, context.Canceled, f.Wait())
		})
	}
}

func TestFlowParallelStopsReadingWithDetachedWrapper(t *testing.T) {
	f := New(Input(make(chan any)))
	f.Add(func(ctx context.Context, in chan any) (chan any, func() error) {
		return f.Parallel(2, func(context.Context, chan any) (chan any, func() error) {
			out := make(chan any)
			close(out)
			return out, func() error { return nil }
		})(context.WithoutCancel(ctx), in)
	})
	f.Go()
	done := make(chan error, 1)
	go func() { done <- f.Wait() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Parallel goes on reading after the end of the flow")
	}
}

// longLivedCtx counts the functions registered for its cancellation, context.AfterFunc calls its method.
type longLivedCtx struct {
	context.Context
	registered atomic.Int64
}

func (c *longLivedCtx) Done() <-chan struct{} { return make(chan struct{}) }

func (c *longLivedCtx) AfterFunc(func()) func() bool {
	c.registered.Add(1)
	return func() bool {
		c.registered.Add(-1)
		return true
	}
}

func TestFlowParallelLeavesNothingInContextOfWrapper(t *testing.T) {
	in := make(chan any)
	close(in)
	ctx := &longLivedCtx{Context: context.Background()}
	f := New(Input(in))
	f.Add(func(_ context.Context, in chan any) (chan any, func() error) {
		return f.Parallel(2, func(_ context.Context, in chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				for range in {
				}
				return nil
			}
		})(ctx, in)
	}).Go()
	require.NoError(t, f.Wait())
	require.Zero(t, ctx.registered.Load())
}

func TestFlowParallelWithoutRunFunction(t *testing.T) {
	const records = 100
	source := func(context.Context, chan any) (chan any, func() error) {
		out := make(chan any, records)
		for i := range records {
			out <- i
		}
		close(out)
		return out, nil
	}
	t.Run("workers read at once", func(t *testing.T) {
		done := make(chan int, 1)
		go func() {
			f := New()
			f.Add(source, f.Parallel(2, func(_ context.Context, in chan any) (chan any, func() error) {
				out := make(chan any, records)
				defer close(out)
				for e := range in {
					out <- e
				}
				return out, nil
			})).Go()
			count := 0
			for range f.Channel() {
				count++
			}
			assert.NoError(t, f.Wait())
			done <- count
		}()
		select {
		case count := <-done:
			require.Equal(t, records, count)
		case <-time.After(5 * time.Second):
			t.Fatal("the workers got no records")
		}
	})
	for name, parallel := range map[string]func(f *Flow, worker Handler) Handler{
		"workers read after the end of the flow":        func(f *Flow, h Handler) Handler { return f.Parallel(4, h) },
		"nested workers read after the end of the flow": func(f *Flow, h Handler) Handler { return f.Parallel(2, f.Parallel(2, h)) },
	} {
		t.Run(name, func(t *testing.T) {
			start, done := make(chan struct{}), make(chan int)
			f := New()
			f.Add(source, func(ctx context.Context, in chan any) (chan any, func() error) {
				ctx, cancel := context.WithCancel(ctx)
				out, fn := parallel(f, func(_ context.Context, in chan any) (chan any, func() error) {
					out := make(chan any)
					close(out)
					go func() {
						<-start
						count := 0
						for range in {
							count++
						}
						done <- count
					}()
					return out, nil
				})(ctx, in)
				return out, func() error {
					defer cancel()
					return fn()
				}
			}).Go()
			require.NoError(t, f.Wait())
			close(start)
			require.Equal(t, records, <-done+<-done+<-done+<-done)
		})
	}
}

func TestFlowParallelWithoutRunFunctionStopsReadingOnError(t *testing.T) {
	for name, records := range map[string]int{"idle input": 0, "record waiting for a worker": 1} {
		t.Run(name, func(t *testing.T) {
			input, fail := make(chan any), make(chan struct{})
			var workersInput chan any
			f := New(Input(input))
			f.Add(f.Parallel(2, func(ctx context.Context, in chan any) (chan any, func() error) {
				workersInput = in
				out := make(chan any)
				go func() {
					defer close(out)
					<-ctx.Done()
				}()
				return out, nil
			}), func(context.Context, chan any) (chan any, func() error) {
				return make(chan any), func() error {
					<-fail
					return errors.New("oh my")
				}
			}).Go()
			for range records {
				input <- 1
			}
			close(fail)
			require.EqualError(t, f.Wait(), "oh my")
			select {
			case _, ok := <-workersInput:
				require.False(t, ok)
			default:
				t.Fatal("Parallel goes on reading after an error")
			}
		})
	}
}

func TestFlowFanOutCanceledWithoutInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := New(Context(ctx))
	source := func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any, 1)
		out <- 1
		close(out)
		return out, func() error {
			<-ctx.Done()
			return nil
		}
	}
	f.Add(f.FanOut(source, source))
	f.Go()
	received := 0
	for range f.Channel() {
		received++
	}
	require.Equal(t, 2, received)
	cancel()
	require.NoError(t, f.Wait())
}

func TestFlowFanOutCanceledWithUnreadRecords(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := New(Context(ctx))
	handler := func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		close(out)
		return out, func() error {
			<-ctx.Done() // with the record in the buffer of the input
			return nil
		}
	}
	f.Add(func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			return Send(ctx, out, 1)
		}
	}, f.FanOut(handler, handler))
	f.Go()
	for range f.Channel() {
		t.Error("unexpected record")
	}
	<-f.copies[0] // the broadcast is over
	cancel()
	require.Equal(t, context.Canceled, f.Wait())
}

func TestFlowFanOutTimeoutOfWrapperAfterBroadcast(t *testing.T) {
	f := New(Input(make(chan any)))
	ended := make(chan struct{})
	f.Add(
		func(ctx context.Context, _ chan any) (chan any, func() error) {
			out := make(chan any)
			close(out)
			return out, func() error {
				<-ctx.Done() // ends only when the flow is canceled
				return ctx.Err()
			}
		},
		func(ctx context.Context, in chan any) (chan any, func() error) {
			ctx, cancel := context.WithCancel(ctx)
			handler := func(ctx context.Context, in chan any) (chan any, func() error) {
				out := make(chan any)
				return out, func() error {
					<-in
					close(out)
					<-ctx.Done()
					return nil
				}
			}
			out, fn := f.FanOut(handler, handler)(ctx, in)
			go func() {
				<-ended
				cancel()
			}()
			return out, fn
		},
	)
	f.Go()
	_, ok := <-f.Channel()
	require.False(t, ok)
	<-f.copies[0]
	close(ended)
	done := make(chan error, 1)
	go func() { done <- f.Wait() }()
	select {
	case err := <-done:
		require.Equal(t, context.Canceled, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the cancellation of the wrapper didn't stop the flow")
	}
}

func TestFlowFanOutCanceledWithDetachedWrapper(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := New(Context(ctx), Input(make(chan any)))
	f.Add(func(flowCtx context.Context, in chan any) (chan any, func() error) {
		detached, cancelWrapper := context.WithCancel(context.WithoutCancel(flowCtx))
		handler := func(context.Context, chan any) (chan any, func() error) {
			out := make(chan any)
			close(out)
			return out, func() error {
				<-flowCtx.Done()
				return nil
			}
		}
		out, fn := f.FanOut(handler, handler)(detached, in)
		return out, func() error {
			defer cancelWrapper() // nothing else ends the broadcast
			return fn()
		}
	})
	f.Go()
	_, ok := <-f.Channel()
	require.False(t, ok)
	cancel()
	done := make(chan error, 1)
	go func() { done <- f.Wait() }()
	select {
	case err := <-done:
		require.Equal(t, context.Canceled, err)
	case <-time.After(5 * time.Second):
		t.Fatal("FanOut waits for its broadcast")
	}
}

func TestFlowBroadcastCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	open, closed := make(chan any), make(chan any)
	close(closed)
	for range 100 { // a select takes a random one if both the context and the source are ready
		record := make(chan any, 1)
		record <- 1
		f := New()
		require.Equal(t, context.Canceled, f.broadcast(ctx, open, nil))
		require.Equal(t, context.Canceled, f.broadcast(ctx, closed, nil), "the source may be closed because of the cancellation")
		require.Equal(t, context.Canceled, f.broadcast(ctx, record, []chan any{make(chan any)}))
	}

	// a stage before a wrapper can see the cancellation of the flow first
	f := New(Context(ctx))
	require.Equal(t, context.Canceled, f.broadcast(context.Background(), closed, nil))
}

// merge blocks sending to the next stage until the flow canceled, the stage below never reads
func TestFlowParallelCanceledOnMerge(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sent := make(chan struct{})
	emitter := func(ctx context.Context, _ chan any) (chan any, func() error) {
		outCh := make(chan any)
		return outCh, func() error {
			defer close(outCh)
			if CID(ctx) != 0 { // the second worker closes its channel without emitting anything
				return nil
			}
			if err := Send(ctx, outCh, 1); err != nil {
				return err
			}
			close(sent)
			return nil
		}
	}

	// consumes nothing from the input channel, so the merged records have nowhere to go
	stalled := func(ctx context.Context, _ chan any) (chan any, func() error) {
		outCh := make(chan any)
		return outCh, func() error {
			defer close(outCh)
			<-ctx.Done()
			return ctx.Err()
		}
	}

	f := New(Context(ctx))
	f.Add(f.Parallel(2, emitter), stalled)

	res := f.Go()
	<-sent
	cancel()
	assert.EqualError(t, res.Wait(), "context canceled")
}

func seedHandler(_ context.Context, _ chan any) (chan any, func() error) {
	inp := make(chan any, 100)
	for i := 1; i <= 100; i++ {
		inp <- i
	}
	close(inp)
	return inp, nil
}

func multiplierHandler(mult, cancelOn int) Handler {

	fn := func(ctx context.Context, ch chan any) (chan any, func() error) {
		resCh := make(chan any)
		metrics := ctx.Value(MetricsContextKey).(*Metrics)

		resFn := func() error {
			log.Print("start multilayer x", mult)
			defer func() {
				log.Print("completed x", mult)
				close(resCh)
			}()

			for e := range ch {
				metrics.Add("iters", 1)
				val := e.(int)
				if cancelOn > 0 && val >= cancelOn {
					return errors.New("oh my, failed")
				}
				// send to resCh with flow.Send helper. Returns error on canceled ctx
				if err := Send(ctx, resCh, val*mult); err != nil {
					log.Print("term ", mult, err)
					return err
				}
			}

			return nil
		}
		return resCh, resFn
	}

	return fn
}

func collectorHandler(ctx context.Context, ch chan any) (chOut chan any, fnRun func() error) {
	resCh := make(chan any, 1)

	calls := 0
	resFn := func() error {
		sum := 0
		log.Print("start collector")
		defer func() {
			resCh <- sum
			close(resCh)
			log.Printf("completed collector, %d (calls:%d)", sum, calls)
		}()

		for {
			select {
			case e, more := <-ch:
				if !more {
					return nil
				}
				val := e.(int)
				sum += val
				calls++

			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return resCh, resFn
}

// flow illustrates the use of a Flow for concurrent pipeline running each handler in separate goroutine.
func ExampleFlow_flow() {

	f := New() // create new empty Flow
	f.Add(     // add handlers. Note: Add can be called multiple times

		// generate 100 initial values.
		func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			// example of non-async handler, Add executes it right away, prior to Go call
			out = make(chan any, 100)
			for i := 1; i <= 100; i++ {
				out <- i
			}
			close(out)      // each handler has to close out channel
			return out, nil // no runnable function for non-async handler
		},

		// pick odd numbers only and multiply
		func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			out = make(chan any)   // each handler makes its out channel
			runFn = func() error { // async handler returns runnable func
				defer close(out) // handler should close out channel
				for e := range in {
					val := e.(int)
					if val%2 == 0 {
						continue
					}
					f.Metrics().Inc("passed") // increment user-define metric "passed"

					// send result to the next stage with flow.Send helper. Also, checks for cancellation
					if err := Send(ctx, out, val*rand.Int()); err != nil { //nolint
						return err
					}
				}
				return nil
			}
			return out, runFn
		},

		// sum all numbers
		func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			out = make(chan any, 1)
			runFn = func() error {
				defer close(out)
				sum := 0
				for {
					select {
					case e, more := <-in:
						if !more {
							out <- sum // send result
							return nil
						}
						val := e.(int)
						sum += val

					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			return out, runFn
		},
	)

	f.Go() // activate flow

	// wait for all handlers to complete
	if err := f.Wait(); err == nil {
		fmt.Printf("all done, result=%v, passed=%d", <-f.Channel(), f.Metrics().Get("passed"))
	}
}

// parallel illustrates the use of a Flow for concurrent pipeline running some handlers in parallel way.
func ExampleFlow_parallel() {

	f := New() // create new empty Flow

	// make flow with mixed singles and parallel handlers
	f.Add(

		// generate 100 initial values in single handler
		func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			out = make(chan any, 100) // example of non-async handler
			for i := 1; i <= 100; i++ {
				out <- i
			}
			close(out)      // each handler has to close out channel
			return out, nil // no runnable function for non-async handler
		},

		// multiple all numbers in 10 parallel handlers
		f.Parallel(10, func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			out = make(chan any) // async handler makes its out channel
			runFn = func() error {
				defer close(out) // handler should close out channel
				for e := range in {
					val := e.(int)
					select {
					// send result to the next stage
					case out <- val * rand.Int(): //nolint
					case <-ctx.Done(): // check for cancellation
						return ctx.Err()
					}
				}
				return nil
			}
			return out, runFn
		}),

		// sum all numbers
		func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			out = make(chan any, 1)
			runFn = func() error {
				defer close(out)
				sum := 0
				for e := range in {
					val := e.(int)
					sum += val
					select {
					case <-ctx.Done():
						return ctx.Err()
					default:
					}
				}
				out <- sum // send result
				return nil
			}
			return out, runFn
		},
	)

	f.Go() // activate flow

	// wait for all handlers to complete
	if err := f.Wait(); err == nil {
		fmt.Printf("all done, result=%v", <-f.Channel())
	}
}

// fanOut illustrates the use of a Flow for fan-out pipeline running same input via multiple handlers.
func ExampleFlow_fanOut() {

	f := New() // create new empty Flow

	f.Add( // add handlers. Note: Add can be called multiple times

		// generate 100 ones.
		func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			out = make(chan any, 100) // example of non-async handler
			for i := 1; i <= 100; i++ {
				out <- 1
			}
			close(out)      // each handler has to close out channel
			return out, nil // no runnable function for non-async handler
		},

		// fanout 100 ones and fork processing for odd and even numbers.
		// each input number passed to both handlers. output channels from both handlers merged together.
		f.FanOut(

			// first handler picks even numbers only and multiply by 2
			func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
				out = make(chan any) // async handler makes its out channel
				runFn = func() error {
					defer close(out) // handler should close out channel
					for e := range in {
						val := e.(int)
						if val%2 != 0 {
							continue
						}
						f.Metrics().Inc("passed even") // increment user-define metric "passed even"
						select {
						case out <- val * 2: // send result to the next stage
						case <-ctx.Done(): // check for cancellation
							return ctx.Err()
						}
					}
					return nil
				}
				return out, runFn
			},

			// second handler picks odd numbers only and multiply by 3
			func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
				out = make(chan any) // async handler makes its out channel
				runFn = func() error {
					defer close(out) // handler should close out channel
					for e := range in {
						val := e.(int)
						if val%2 == 0 {
							continue
						}
						f.Metrics().Inc("passed odd") // increment user-define metric "passed odd"
						select {
						case out <- val * 3: // send result to the next stage
						case <-ctx.Done(): // check for cancellation
							return ctx.Err()
						}
					}
					return nil
				}
				return out, runFn
			},
		),

		// sum all numbers
		func(ctx context.Context, in chan any) (out chan any, runFn func() error) {
			out = make(chan any, 1)
			runFn = func() error {
				defer close(out)
				sum := 0
				// same loop as above, illustrates different way of reading from channel.
				for {
					select {
					case val, ok := <-in:
						if !ok {
							out <- sum // send result
							return nil
						}
						sum += val.(int)
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			return out, runFn
		},
	)

	f.Go() // activate flow

	// wait for all handlers to complete
	if err := f.Wait(); err == nil {
		fmt.Printf("all done, result=%v, odd=%d, even=%d",
			<-f.Channel(), f.Metrics().Get("passed odd"), f.Metrics().Get("passed even"))
	}
}

func TestRecvFromInputClosedOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	closed := make(chan any)
	close(closed)
	val, err := Recv(ctx, closed)
	require.NoError(t, err)
	require.Nil(t, val)

	cancel()
	for range 100 { // a select takes a random one if both the context and the channel are ready
		_, err = Recv(ctx, closed)
		require.Equal(t, context.Canceled, err)
	}
}
