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

func waitFor(t *testing.T, f *Flow) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Wait doesn't return")
		return nil
	}
}

func TestFlowWrapperCancelsAfterStageReturns(t *testing.T) {
	for name, stage := range map[string]func(f *Flow, h Handler) Handler{
		"Parallel": func(f *Flow, h Handler) Handler { return f.Parallel(2, h) },
		"FanOut":   func(f *Flow, h Handler) Handler { return f.FanOut(h, h) },
	} {
		t.Run(name, func(t *testing.T) {
			in := make(chan any)
			close(in)
			f := New(Input(in))
			f.Add(func(ctx context.Context, in chan any) (chan any, func() error) {
				ctx, cancel := context.WithCancel(ctx)
				out, fn := stage(f, func(ctx context.Context, _ chan any) (chan any, func() error) {
					out := make(chan any)
					return out, func() error {
						close(out)
						<-ctx.Done()
						return nil
					}
				})(ctx, in)
				return out, func() error {
					defer cancel()
					return fn()
				}
			}).Go()
			require.NoError(t, waitFor(t, f))
		})
	}
}

func TestFlowFanOutReadsLastRecordAfterCancellation(t *testing.T) {
	source := func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			<-ctx.Done()
			out <- "total"
			return nil
		}
	}
	drain := func(_ context.Context, in chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			for range in {
			}
			return nil
		}
	}
	failed := func(context.Context, chan any) (chan any, func() error) {
		return make(chan any), func() error { return errors.New("failed") }
	}
	f := New()
	f.Add(source, f.FanOut(drain, drain), failed).Go()
	require.EqualError(t, waitFor(t, f), "failed")
}

func TestFlowFanOutKeepsResultsAfterTimeoutOfNestedParallel(t *testing.T) {
	const records = 100
	ended := make(chan struct{})
	in := make(chan any)
	close(in)
	f := New(Input(in))
	limited := func(ctx context.Context, in chan any) (chan any, func() error) {
		ctx, cancel := context.WithTimeout(ctx, 0)
		out, fn := f.Parallel(2, func(ctx context.Context, _ chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				<-ctx.Done()
				return nil
			}
		})(ctx, in)
		return out, func() error {
			defer close(ended)
			defer cancel()
			return fn()
		}
	}
	sender := func(context.Context, chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			<-ended
			for i := range records {
				out <- i
			}
			return nil
		}
	}
	f.Add(f.FanOut(limited, sender)).Go()
	received := make(chan int, 1)
	go func() {
		count := 0
		for range f.Channel() {
			count++
		}
		received <- count
	}()
	require.NoError(t, waitFor(t, f))
	require.Equal(t, records, <-received)
}

func TestFlowWaitsForWorkersWithClosedOutputs(t *testing.T) {
	for name, stage := range map[string]func(f *Flow, h Handler) Handler{
		"Parallel": func(f *Flow, h Handler) Handler { return f.Parallel(2, h) },
		"FanOut":   func(f *Flow, h Handler) Handler { return f.FanOut(h, h) },
	} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			var finished atomic.Int32
			in := make(chan any)
			close(in)
			f := New(Input(in))
			f.Add(stage(f, func(context.Context, chan any) (chan any, func() error) {
				out := make(chan any)
				return out, func() error {
					close(out)
					<-release
					finished.Add(1)
					return nil
				}
			})).Go()
			select {
			case _, ok := <-f.Channel():
				require.False(t, ok)
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("the output waits for the workers")
			}
			done := make(chan error, 1)
			go func() { done <- f.Wait() }()
			select {
			case <-done:
				close(release)
				t.Fatal("Wait returned before the workers")
			case <-time.After(20 * time.Millisecond):
			}
			close(release)
			require.NoError(t, <-done)
			assert.Equal(t, int32(2), finished.Load())
		})
	}
}

func TestFlowTimeoutOfWrapperWithPendingRecord(t *testing.T) {
	source := func(ctx context.Context, _ chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			<-ctx.Done()
			return ctx.Err()
		}
	}
	for name, stage := range map[string]func(f *Flow, h Handler) Handler{
		"Parallel": func(f *Flow, h Handler) Handler { return f.Parallel(2, h) },
		"FanOut":   func(f *Flow, h Handler) Handler { return f.FanOut(h, h) },
	} {
		t.Run(name, func(t *testing.T) {
			f := New()
			f.Add(source, func(ctx context.Context, in chan any) (chan any, func() error) {
				ctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
				out, fn := stage(f, func(_ context.Context, in chan any) (chan any, func() error) {
					out := make(chan any)
					return out, func() error {
						defer close(out)
						out <- 1
						<-in
						return nil
					}
				})(ctx, in)
				return out, func() error {
					defer cancel()
					return fn()
				}
			}).Go()
			require.Equal(t, context.DeadlineExceeded, waitFor(t, f))
		})
	}
}

func TestFlowEndsWithDetachedWrapper(t *testing.T) {
	for name, stage := range map[string]func(f *Flow, h Handler) Handler{
		"Parallel": func(f *Flow, h Handler) Handler { return f.Parallel(2, h) },
		"FanOut":   func(f *Flow, h Handler) Handler { return f.FanOut(h, h) },
	} {
		t.Run(name, func(t *testing.T) {
			in := make(chan any)
			defer close(in)
			f := New(Input(in))
			f.Add(func(ctx context.Context, in chan any) (chan any, func() error) {
				return stage(f, func(context.Context, chan any) (chan any, func() error) {
					out := make(chan any)
					close(out)
					return out, func() error { return nil }
				})(context.WithoutCancel(ctx), in)
			}).Go()
			require.NoError(t, waitFor(t, f))
		})
	}
}

func TestFlowFanOutKeepsResultsAfterTimeoutOfNestedFanOut(t *testing.T) {
	const records = 1000
	expired := make(chan struct{})
	in := make(chan any)
	f := New(Input(in))
	limited := func(ctx context.Context, in chan any) (chan any, func() error) {
		ctx, cancel := context.WithTimeout(ctx, 0)
		drain := func(_ context.Context, in chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				for range in {
				}
				return nil
			}
		}
		out, fn := f.FanOut(drain, drain)(ctx, in)
		return out, func() error {
			defer cancel()
			<-ctx.Done()
			close(expired)
			return fn()
		}
	}
	sender := func(context.Context, chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			defer close(in)
			<-expired
			for i := range records {
				out <- i
			}
			return nil
		}
	}
	f.Add(f.FanOut(limited, sender)).Go()
	received := make(chan int, 1)
	go func() {
		count := 0
		for range f.Channel() {
			count++
		}
		received <- count
	}()
	require.NoError(t, waitFor(t, f))
	require.Equal(t, records, <-received)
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
		copies int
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
					<-ctx.Done()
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

func TestFlowParallelReadsTheRestAfterCancellation(t *testing.T) {
	source := func(context.Context, chan any) (chan any, func() error) {
		out := make(chan any)
		return out, func() error {
			defer close(out)
			for i := range 1000 {
				out <- i // without the context, somebody has to read it
			}
			return nil
		}
	}
	worker := func(onRecord func() error) Handler {
		return func(_ context.Context, in chan any) (chan any, func() error) {
			out := make(chan any)
			return out, func() error {
				defer close(out)
				for range in {
					if err := onRecord(); err != nil {
						return err
					}
				}
				return nil
			}
		}
	}

	tests := []struct {
		name    string
		stage   func(f *Flow) Handler
		wantErr string
	}{
		{name: "a worker fails", wantErr: "failed", stage: func(f *Flow) Handler {
			var records atomic.Int32
			return f.Parallel(2, worker(func() error {
				if records.Add(1) == 5 {
					return errors.New("failed")
				}
				return nil
			}))
		}},
		{name: "a wrapper cancels and ignores the error", stage: func(f *Flow) Handler {
			return func(ctx context.Context, in chan any) (chan any, func() error) {
				ctx, cancel := context.WithCancel(ctx)
				out, fn := f.Parallel(2, worker(func() error { cancel(); return nil }))(ctx, in)
				go func() {
					defer cancel()
					_ = fn()
				}()
				return out, nil
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := New()
			f.Add(source, tt.stage(f)).Go()
			done := make(chan error, 1)
			go func() { done <- f.Wait() }()
			select {
			case err := <-done:
				if tt.wantErr == "" {
					require.NoError(t, err)
					return
				}
				require.EqualError(t, err, tt.wantErr)
			case <-time.After(5 * time.Second):
				t.Fatal("Wait doesn't return")
			}
		})
	}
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
