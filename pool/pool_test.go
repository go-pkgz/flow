package pool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPool(t *testing.T) {

	poolTest := func(poolSize, batchSize int, chunks bool, workerChSize, resChSize int) {
		type inpRec struct {
			Num int
			Fld string
		}

		worker := func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
			rec := v.(inpRec)
			if rec.Num%10 == 0 {
				err := sender(fmt.Sprintf("%s-%03d", rec.Fld, rec.Num))
				require.NoError(t, err)
			}
			Metrics(ctx).Inc("count")
			return nil
		}

		var opts []Option
		if chunks {
			opts = append(opts, ChunkFn(func(v any) string {
				return v.(inpRec).Fld
			}))
		}
		opts = append(opts, Batch(batchSize), ResChanSize(resChSize), WorkerChanSize(workerChSize))
		p := New(poolSize, worker, opts...)

		ctx := context.Background()
		cursor, err := p.Go(ctx)
		require.NoError(t, err)

		go func() {
			for i := range 1000 {
				p.Submit(inpRec{Num: i, Fld: fmt.Sprintf("val-%03d", i)})
			}
			p.Close()
		}()

		n := 0
		var res []string
		var v any
		for cursor.Next(ctx, &v) {
			log.Printf("%+v", v)
			res = append(res, v.(string))
			n++
		}
		require.NoError(t, cursor.Err())
		require.Equal(t, 100, n)
		assert.Equal(t, 1000, p.Metrics().Get("count"))
		sort.Strings(res)
		require.Equal(t, []string{"val-000-000", "val-010-010", "val-020-020", "val-030-030", "val-040-040", "val-050-050",
			"val-060-060", "val-070-070", "val-080-080", "val-090-090", "val-100-100", "val-110-110", "val-120-120",
			"val-130-130", "val-140-140", "val-150-150", "val-160-160", "val-170-170", "val-180-180", "val-190-190",
			"val-200-200", "val-210-210", "val-220-220", "val-230-230", "val-240-240", "val-250-250", "val-260-260",
			"val-270-270", "val-280-280", "val-290-290", "val-300-300", "val-310-310", "val-320-320", "val-330-330",
			"val-340-340", "val-350-350", "val-360-360", "val-370-370", "val-380-380", "val-390-390", "val-400-400",
			"val-410-410", "val-420-420", "val-430-430", "val-440-440", "val-450-450", "val-460-460", "val-470-470",
			"val-480-480", "val-490-490", "val-500-500", "val-510-510", "val-520-520", "val-530-530", "val-540-540",
			"val-550-550", "val-560-560", "val-570-570", "val-580-580", "val-590-590", "val-600-600", "val-610-610",
			"val-620-620", "val-630-630", "val-640-640", "val-650-650", "val-660-660", "val-670-670", "val-680-680",
			"val-690-690", "val-700-700", "val-710-710", "val-720-720", "val-730-730", "val-740-740", "val-750-750",
			"val-760-760", "val-770-770", "val-780-780", "val-790-790", "val-800-800", "val-810-810", "val-820-820",
			"val-830-830", "val-840-840", "val-850-850", "val-860-860", "val-870-870", "val-880-880", "val-890-890",
			"val-900-900", "val-910-910", "val-920-920", "val-930-930", "val-940-940", "val-950-950", "val-960-960",
			"val-970-970", "val-980-980", "val-990-990"}, res)
	}

	tbl := []struct {
		poolSize, batchSize     int
		workerChSize, resChSize int
	}{
		{poolSize: 1, batchSize: 1, workerChSize: 1, resChSize: 1},
		{poolSize: 1, batchSize: 1, workerChSize: 0, resChSize: 0},
		{poolSize: 1, batchSize: 10, workerChSize: 10, resChSize: 10},
		{poolSize: 1, batchSize: 12, workerChSize: 1, resChSize: 10},
		{poolSize: 1, batchSize: 100, workerChSize: 10, resChSize: 1},
		{poolSize: 1, batchSize: 123, workerChSize: 1, resChSize: 1},
		{poolSize: 3, batchSize: 1, workerChSize: 1, resChSize: 1},
		{poolSize: 3, batchSize: 5, workerChSize: 1, resChSize: 1},
		{poolSize: 3, batchSize: 10, workerChSize: 1, resChSize: 1},
		{poolSize: 3, batchSize: 100, workerChSize: 1, resChSize: 1},
		{poolSize: 3, batchSize: 105, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 1, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 10, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 11, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 50, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 90, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 100, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 345, workerChSize: 1, resChSize: 1},
		{poolSize: 8, batchSize: 345, workerChSize: 0, resChSize: 0},
		{poolSize: 0, batchSize: 345, workerChSize: 0, resChSize: 0},
		{poolSize: 77, batchSize: 5, workerChSize: 1, resChSize: 1},
	}

	for i, tt := range tbl {
		t.Run(fmt.Sprintf("%d %d:%d", i, tt.poolSize, tt.batchSize), func(t *testing.T) {
			poolTest(tt.poolSize, tt.batchSize, true, tt.workerChSize, tt.resChSize)
			poolTest(tt.poolSize, tt.batchSize, false, tt.workerChSize, tt.resChSize)
		})
	}
}

func TestPoolWithStruct(t *testing.T) {

	type resp struct {
		k1 string
		k2 int
		k3 string
		k4 []string
		k5 bool
	}

	p := New(4, func(ctx context.Context, inpRec any, sender SenderFn, store WorkerStore) error {
		i := inpRec.(int)
		r := resp{k1: "rec" + strconv.Itoa(i), k2: i, k3: "something", k4: []string{"foo", "bar"}, k5: true}
		return sender(r)
	})

	go func() {
		for i := range 1000 {
			p.Submit(i)
			time.Sleep(time.Millisecond * time.Duration(rand.Intn(3))) //nolint gosec
		}
		p.Close()
	}()
	c, err := p.Go(context.Background())
	require.NoError(t, err)

	var recs []resp
	var v resp
	for c.Next(context.Background(), &v) {
		recs = append(recs, v)
	}
	require.NoError(t, c.Err())
	assert.Equal(t, 1000, len(recs))

	sort.Slice(recs, func(i, j int) bool { return recs[i].k2 < recs[j].k2 })
	assert.Equal(t, resp{k1: "rec0", k2: 0, k3: "something", k4: []string{"foo", "bar"}, k5: true}, recs[0])
	assert.Equal(t, resp{k1: "rec999", k2: 999, k3: "something", k4: []string{"foo", "bar"}, k5: true}, recs[999])
}

func TestPoolWithStore(t *testing.T) {

	worker := func(ctx context.Context, v any, send SenderFn, store WorkerStore) error {
		store.Set("counter", store.GetInt("counter")+1)
		Metrics(ctx).Add("c", 1)
		require.NoError(t, send("something"))
		return nil
	}

	var counts int64
	completion := func(ctx context.Context, store WorkerStore) error {
		count := store.GetInt("counter")
		cc := atomic.AddInt64(&counts, int64(count))
		assert.True(t, count > 0)
		log.Printf("%d %d [%d]", count, cc, WorkerID(ctx))
		return nil
	}

	ctx := context.Background()

	p := New(7, worker, OnCompletion(completion), ResChanSize(1001))
	_, err := p.Go(ctx)
	require.NoError(t, err)

	go func() {
		for range 1000 {
			p.Submit("line")
			time.Sleep(time.Millisecond * time.Duration(rand.Intn(3))) //nolint gosec
		}
		p.Close()
	}()

	shortCtx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	assert.EqualError(t, p.Wait(shortCtx), "context deadline exceeded")

	assert.NoError(t, p.Wait(context.Background()))
	assert.Equal(t, int64(1000), counts)
	assert.Equal(t, 1000, p.Metrics().Get("c"))
}

func TestPoolWaitDrainsResults(t *testing.T) {

	worker := func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
		return sender(v)
	}

	p := New(4, worker) // all defaults, i.e. unbuffered response channel
	_, err := p.Go(context.Background())
	require.NoError(t, err)

	go func() {
		for i := range 100 {
			p.Submit(i)
		}
		p.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	assert.NoError(t, p.Wait(ctx), "wait completes with the cursor ignored")
}

func TestPoolWaitReturnsWorkerError(t *testing.T) {

	worker := func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
		return errors.New("some error")
	}

	p := New(1, worker)
	_, err := p.Go(context.Background())
	require.NoError(t, err)

	p.Submit("something")
	p.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	assert.EqualError(t, p.Wait(ctx), "worker 0 failed: some error")
}

func TestPoolBatchError(t *testing.T) {
	recordErr := errors.New("bad record")
	for _, tt := range []struct {
		size int
		want string
	}{
		{1, "worker 1 failed: bad record"},
		{10, "worker 1 failed in flush: bad record"},
	} {
		t.Run(strconv.Itoa(tt.size), func(t *testing.T) {
			worker := func(ctx context.Context, _ any, _ SenderFn, _ WorkerStore) error {
				assert.Equal(t, 1, WorkerID(ctx))
				return recordErr
			}
			p := New(2, worker, Batch(tt.size), ContinueOnError, ChunkFn(func(v any) string { return v.(string) }))
			cursor, err := p.Go(context.Background())
			require.NoError(t, err)
			p.Submit("a") // routed to worker 1
			p.Close()

			_, err = cursor.All(context.Background())
			require.EqualError(t, err, tt.want)
			require.ErrorIs(t, err, recordErr)
		})
	}
}

func TestPoolBatchBufferCapacity(t *testing.T) {
	worker := func(context.Context, any, SenderFn, WorkerStore) error { return nil }
	for _, tt := range []struct{ workers, batch, want int }{{100, 2, 2}, {2, 100, 2}, {5, 5, 5}} {
		t.Run(fmt.Sprintf("%d workers, batch %d", tt.workers, tt.batch), func(t *testing.T) {
			for _, buf := range New(tt.workers, worker, Batch(tt.batch)).buf {
				assert.Equal(t, tt.want, cap(buf))
			}
		})
	}
}

func TestPoolWaitNotActivated(t *testing.T) {
	p := New(1, func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error { return nil })
	assert.EqualError(t, p.Wait(context.Background()), "workers poll not activated")
}

func TestPoolCanceled(t *testing.T) {

	worker := func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
		time.Sleep(100 * time.Millisecond)
		return sender(v)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*500)
	defer cancel()

	p := New(7, worker)

	cursor, err := p.Go(ctx)
	require.NoError(t, err)

	go func() {
		for range 1000 {
			p.Submit("line")
			time.Sleep(time.Millisecond * 100)
		}
		p.Close()
	}()

	n := 0
	var v any
	for cursor.Next(ctx, &v) {
		n++
	}
	assert.True(t, n < 1000)
	assert.EqualError(t, cursor.Err(), "context deadline exceeded")
	assert.EqualError(t, ctx.Err(), context.DeadlineExceeded.Error())
}

func TestPoolCanceledWithoutReader(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := New(4, func(_ context.Context, v any, sender SenderFn, _ WorkerStore) error { return sender(v) }, ContinueOnError)
	cursor, err := p.Go(ctx)
	require.NoError(t, err)
	cancel()

	select {
	case _, ok := <-p.respCh: // closed when all workers are done
		require.False(t, ok, "a worker waits for a reader")
	case <-time.After(5 * time.Second):
		t.Fatal("workers are still running")
	}
	assert.False(t, cursor.Next(context.Background(), new(any)))
	assert.ErrorIs(t, cursor.Err(), context.Canceled)
}

func TestPoolCanceledWithDroppedRecords(t *testing.T) {
	for i := range 100 { // the worker finds the input closed and the context canceled, any of them can win
		var opts []Option
		if i%2 == 0 {
			opts = append(opts, ContinueOnError)
		}
		opts = append(opts, OnCompletion(func(context.Context, WorkerStore) error {
			t.Error("completion called after the cancellation")
			return nil
		}))
		started, release := make(chan struct{}), make(chan struct{})
		p := New(1, func(context.Context, any, SenderFn, WorkerStore) error {
			close(started)
			<-release
			return nil
		}, opts...)
		ctx, cancel := context.WithCancel(context.Background())
		_, err := p.Go(ctx)
		require.NoError(t, err)

		p.Submit(1)
		<-started
		cancel()
		p.Submit(2) // dropped, nobody reads it
		p.Close()
		close(release)
		require.ErrorIs(t, p.Wait(context.Background()), context.Canceled)
	}
}

func TestPoolCompletionErrorAfterCancel(t *testing.T) {
	for name, opts := range map[string][]Option{"default": nil, "continue on error": {ContinueOnError}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			opts := append(opts, OnCompletion(func(ctx context.Context, _ WorkerStore) error {
				cancel()
				<-ctx.Done()
				return errors.New("failed")
			}))
			p := New(1, func(context.Context, any, SenderFn, WorkerStore) error { return nil }, opts...)
			cursor, err := p.Go(ctx)
			require.NoError(t, err)
			p.Close()
			_, err = cursor.All(context.Background())
			require.EqualError(t, err, "complete func for 0 failed: failed")
		})
	}
}

func TestPoolCanceledInCompletion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := New(1, func(context.Context, any, SenderFn, WorkerStore) error { return errors.New("failed") },
		ContinueOnError, Batch(10), OnCompletion(func(ctx context.Context, _ WorkerStore) error {
			cancel()
			<-ctx.Done()
			return nil
		}))
	cursor, err := p.Go(ctx)
	require.NoError(t, err)
	p.Submit(1)
	p.Close() // the batch is not full, the record is processed after Close
	require.NoError(t, p.Wait(context.Background()), "only the cursor returns the error of a record")
	assert.False(t, cursor.Next(context.Background(), new(any)))
	require.EqualError(t, cursor.Err(), "worker 0 failed in flush: failed")
}

// ownDone has a channel of its own, so contexts derived from it are canceled later, in another goroutine
type ownDone struct {
	context.Context
	done chan struct{}
}

func (c ownDone) Done() <-chan struct{} { return c.done }

func (c ownDone) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func TestPoolCanceledBeforeFlush(t *testing.T) {
	for range 20 { // the closed input and the cancellation are ready together, select takes either
		started, release := make(chan struct{}), make(chan struct{})
		var processed []any
		p := New(1, func(_ context.Context, v any, _ SenderFn, _ WorkerStore) error {
			if v == 2 {
				close(started)
				<-release
			}
			processed = append(processed, v)
			return nil
		}, Batch(2))
		ctx, cancel := context.WithCancel(context.Background())
		_, err := p.Go(ctx)
		require.NoError(t, err)
		p.Submit(1)
		p.Submit(2)
		<-started
		p.Submit(3) // stays in the buffer
		cancel()
		p.Close()
		close(release)
		require.ErrorIs(t, p.Wait(context.Background()), context.Canceled)
		require.NotContains(t, processed, 3)
	}
}

func TestPoolCanceledDuringFlush(t *testing.T) {
	for name, opts := range map[string][]Option{"fail fast": nil, "continue on error": {ContinueOnError}} {
		t.Run(name, func(t *testing.T) {
			started := make(chan struct{}, 2)
			opts := append(opts, Batch(10), OnCompletion(func(context.Context, WorkerStore) error {
				t.Error("completion called after the cancellation")
				return nil
			}))
			p := New(1, func(ctx context.Context, _ any, _ SenderFn, _ WorkerStore) error {
				started <- struct{}{}
				<-ctx.Done()
				return nil
			}, opts...)
			ctx := ownDone{Context: context.Background(), done: make(chan struct{})}
			_, err := p.Go(ctx)
			require.NoError(t, err)
			p.Submit(1)
			p.Close()
			<-started // the batch is not full, the record is processed after Close
			close(ctx.done)
			require.ErrorIs(t, p.Wait(context.Background()), context.Canceled)
		})
	}
}

func TestPoolCanceledDuringBatch(t *testing.T) {
	run := func(t *testing.T, submits int, opts ...Option) (calls []any, err error) {
		opts = append(opts, OnCompletion(func(context.Context, WorkerStore) error {
			t.Error("completion called after the cancellation")
			return nil
		}))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		submitted := make(chan struct{})
		p := New(1, func(_ context.Context, v any, _ SenderFn, _ WorkerStore) error {
			calls = append(calls, v)
			<-submitted
			if v == 2 {
				cancel()
			}
			return nil
		}, opts...)
		_, err = p.Go(ctx)
		require.NoError(t, err)
		for i := range submits {
			p.Submit(i + 1)
		}
		p.Close()
		close(submitted)
		err = p.Wait(context.Background())
		return calls, err
	}

	for _, tt := range []struct {
		name    string
		submits int
		opts    []Option
	}{
		{name: "full batch", submits: 4, opts: []Option{Batch(4), WorkerChanSize(1)}},
		{name: "last partial batch", submits: 3, opts: []Option{Batch(4)}},
		{name: "batches in the queue", submits: 40, opts: []Option{Batch(2), WorkerChanSize(20)}},
		{name: "single records in the queue", submits: 20, opts: []Option{WorkerChanSize(20)}},
	} {
		for name, opts := range map[string][]Option{"fail fast": nil, "continue on error": {ContinueOnError}} {
			t.Run(tt.name+", "+name, func(t *testing.T) {
				for range 20 { // the queue and the cancellation can both be ready, any of them can win
					calls, err := run(t, tt.submits, append(opts, tt.opts...)...)
					require.ErrorIs(t, err, context.Canceled)
					require.Equal(t, []any{1, 2}, calls)
				}
			})
		}
	}
}

func TestPoolErrorStopsBatchOfOtherWorker(t *testing.T) {
	started := make(chan struct{})
	var calls []any
	p := New(2, func(ctx context.Context, v any, _ SenderFn, _ WorkerStore) error {
		if v == "fails" {
			<-started
			return errors.New("failed")
		}
		calls = append(calls, v)
		if v == 1 {
			close(started)
			<-ctx.Done()
		}
		return nil
	}, Batch(3), WorkerChanSize(1), ChunkFn(func(v any) string {
		if v == "fails" {
			return "a" // the second worker
		}
		return "d" // the first worker
	}))
	_, err := p.Go(context.Background())
	require.NoError(t, err)
	for _, v := range []any{1, 2, 3, "fails"} {
		p.Submit(v)
	}
	p.Close()
	require.ErrorContains(t, p.Wait(context.Background()), "failed")
	assert.Equal(t, []any{1}, calls)
}

func TestPoolError(t *testing.T) {
	worker := func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
		Metrics(ctx).Inc("calls")
		if rand.Intn(10) > 5 { //nolint gosec
			return errors.New("some error")
		}
		// require.NoError(t, sender(v))
		return nil
	}

	p := New(7, worker, Batch(5), ResChanSize(1))

	cursor, err := p.Go(context.Background())
	require.NoError(t, err)

	go func() {
		for range 1000 {
			p.Submit("line")
		}
		p.Close()
		t.Log("closed")
	}()

	vals, err := cursor.All(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "some error")
	assert.True(t, len(vals) < 1000)
	assert.True(t, p.Metrics().Get("calls") < 1000)

	_, err = p.Go(context.Background())
	assert.EqualError(t, err, "workers poll already activated")
}

// a worker could block forever after an error of another one
func TestPoolErrorStopsOtherWorkers(t *testing.T) {
	const failing, waiting = "a", "d"
	run := func(t *testing.T, wait WorkerFn, opts ...Option) (p *Workers, cursor Cursor) {
		t.Helper()
		started := make(chan struct{})
		p = New(2, func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
			if v == failing {
				<-started
				return errors.New("failed")
			}
			close(started)
			return wait(ctx, v, sender, store)
		}, append(opts, ChunkFn(func(v any) string { return v.(string) }))...)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		cursor, err := p.Go(ctx)
		require.NoError(t, err)
		p.Submit(waiting)
		p.Submit(failing)
		p.Close()
		return p, cursor
	}
	withTimeout := func(t *testing.T) context.Context {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		return ctx
	}
	untilDone := func(ctx context.Context, _ any, _ SenderFn, _ WorkerStore) error {
		<-ctx.Done()
		return ctx.Err()
	}

	t.Run("waiting for the context, with Wait", func(t *testing.T) {
		p, _ := run(t, untilDone)
		require.ErrorContains(t, p.Wait(withTimeout(t)), "failed: failed")
	})

	t.Run("waiting for the context, with the cursor", func(t *testing.T) {
		_, cursor := run(t, untilDone)
		_, err := cursor.All(withTimeout(t))
		require.ErrorContains(t, err, "failed: failed")
	})

	t.Run("sending a result nobody reads", func(t *testing.T) {
		sent := make(chan error, 1)
		p, _ := run(t, func(_ context.Context, v any, sender SenderFn, _ WorkerStore) error {
			err := sender(v)
			sent <- err
			return err
		})
		select {
		case err := <-sent:
			require.ErrorIs(t, err, context.Canceled)
		case <-withTimeout(t).Done():
			t.Fatal("sender is still blocked")
		}
		require.ErrorContains(t, p.Wait(withTimeout(t)), "failed: failed")
	})

	t.Run("without completion", func(t *testing.T) {
		p, _ := run(t, func(ctx context.Context, _ any, _ SenderFn, _ WorkerStore) error {
			<-ctx.Done()
			return nil
		}, Batch(10), OnCompletion(func(context.Context, WorkerStore) error {
			t.Error("completion called after an error of another worker")
			return nil
		}))
		require.ErrorContains(t, p.Wait(withTimeout(t)), "failed in flush: failed")
	})
}

func TestPoolErrorContinue(t *testing.T) {

	worker := func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
		Metrics(ctx).Inc("calls")
		if rand.Intn(10) > 5 { //nolint gosec
			Metrics(ctx).Inc("errs")
			return errors.New("some error")
		}
		require.NoError(t, sender(v))
		Metrics(ctx).Inc("sent")
		time.Sleep(time.Duration(rand.Intn(10)) * time.Millisecond) //nolint

		return nil
	}

	p := New(56, worker, Batch(11), ResChanSize(1), ContinueOnError)
	cursor, err := p.Go(context.Background())
	require.NoError(t, err)

	go func() {
		for range 1000 {
			p.Submit("line")
			time.Sleep(time.Duration(rand.Intn(1000)) * time.Nanosecond) //nolint
		}
		p.Close()
	}()

	vals, err := cursor.All(context.Background())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "some error")
	assert.Equal(t, 1000, p.Metrics().Get("calls"), "workers called 1000 times")
	assert.Equal(t, 1000-p.Metrics().Get("errs"), len(vals), "all valid responses retrieved")

	t.Logf("%s", p.Metrics())
	_, err = p.Go(context.Background())
	assert.EqualError(t, err, "workers poll already activated")
}

func TestPoolCompletionError(t *testing.T) {
	for name, options := range map[string][]Option{"default": nil, "continue on error": {ContinueOnError}} {
		t.Run(name, func(t *testing.T) {
			worker := func(_ context.Context, v any, sender SenderFn, _ WorkerStore) error { return sender(v) }
			onCompletion := OnCompletion(func(context.Context, WorkerStore) error { return errors.New("failed") })
			p := New(1, worker, append(options, onCompletion)...)
			cursor, err := p.Go(context.Background())
			require.NoError(t, err)
			go func() {
				p.Submit("line")
				p.Close()
			}()
			vals, err := cursor.All(context.Background())
			require.EqualError(t, err, "complete func for 0 failed: failed")
			assert.Equal(t, []any{"line"}, vals)
		})
	}
}

func TestPoolSubmitConcurrent(t *testing.T) {

	worker := func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
		return sender(v)
	}

	// chunkFn sends everything to the same worker, i.e. all producers share a single batch buffer
	p := New(4, worker, Batch(10), ChunkFn(func(v any) string { return "single" }))
	cursor, err := p.Go(context.Background())
	require.NoError(t, err)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(producer int) {
			defer wg.Done()
			for j := range 100 {
				p.Submit(fmt.Sprintf("%d-%03d", producer, j))
			}
		}(i)
	}

	go func() {
		wg.Wait()
		p.Close()
	}()

	res, err := cursor.All(context.Background())
	require.NoError(t, err)
	require.Equal(t, 800, len(res), "all submitted records processed")

	seen := map[string]bool{}
	for _, v := range res {
		seen[v.(string)] = true
	}
	assert.Equal(t, 800, len(seen), "each record processed once")
}

func TestPoolSubmitAfterTermination(t *testing.T) {

	// submit in the background, the returned channel closed as soon as all submits returned
	submitAll := func(p *Workers) chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := range 100 {
				p.Submit(i)
			}
		}()
		return done
	}

	requireDone := func(t *testing.T, done chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("submit blocked after the pool terminated")
		}
	}

	t.Run("worker failed", func(t *testing.T) {
		p := New(1, func(ctx context.Context, v any, sender SenderFn, store WorkerStore) error {
			return errors.New("some error")
		})
		cursor, err := p.Go(context.Background())
		require.NoError(t, err)
		go func() { _, _ = cursor.All(context.Background()) }() // consume results to let the pool complete

		requireDone(t, submitAll(p))
	})

	t.Run("context canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		started, once := make(chan struct{}), sync.Once{}
		p := New(1, func(wCtx context.Context, v any, sender SenderFn, store WorkerStore) error {
			once.Do(func() { close(started) })
			<-wCtx.Done() // hold the worker to make submits pile up
			return nil
		})
		cursor, err := p.Go(ctx)
		require.NoError(t, err)
		go func() { _, _ = cursor.All(context.Background()) }() // consume results to let the pool complete

		done := submitAll(p)
		<-started
		cancel()
		requireDone(t, done)
	})
}

func TestWorkers_SubmitWithChunks(t *testing.T) {
	tbl := []struct {
		inp      string
		poolSize int
		buf      [][]any
	}{
		{"test", 7, [][]any{{"test"}, {}, {}, {}, {}, {}, {}}},
		{"test2", 7, [][]any{{}, {}, {}, {"test2"}, {}, {}, {}}},
		{"test3", 7, [][]any{{}, {}, {"test3"}, {}, {}, {}, {}}},
		{"test123", 7, [][]any{{}, {}, {"test123"}, {}, {}, {}, {}}},
		{"test123", 1, [][]any{{"test123"}}},
		{"test12345", 1, [][]any{{"test12345"}}},
		{"zzzz", 2, [][]any{{"zzzz"}, {}}},
		{"xxxx", 2, [][]any{{}, {"xxxx"}}},
	}

	wk := func(ctx context.Context, inpRec any, sender SenderFn, store WorkerStore) error {
		return nil
	}

	for i, tt := range tbl {

		p := New(tt.poolSize, wk, Batch(5), ChunkFn(func(val any) string {
			return val.(string) + "$"
		}))

		t.Run(strconv.Itoa(i), func(t *testing.T) {
			p.Submit(tt.inp)
			assert.Equal(t, tt.buf, p.buf)
		})
	}

}

func TestWorkers_SubmitNoChunkFn(t *testing.T) {

	wk := func(ctx context.Context, inpRec any, sender SenderFn, store WorkerStore) error {
		return nil
	}

	p := New(8, wk, Batch(1000))

	for i := range 1000 {
		p.Submit("something " + strconv.Itoa(i))
	}

	tot := 0
	for j := range 8 {
		tot += len(p.buf[j])
		assert.True(t, len(p.buf[j]) > 0 && len(p.buf[j]) < 1000)
	}
	assert.Equal(t, 1000, tot)

}

// illustrates basic use of workers pool
func ExampleWorkers_basic() {

	workerFn := func(ctx context.Context, inpRec any, sender SenderFn, store WorkerStore) error {
		v, ok := inpRec.(string)
		if !ok {
			return errors.New("incorrect input type")
		}
		// do something with v
		res := strings.ToUpper(v)

		// send response
		return sender(res)
	}

	p := New(8, workerFn) // create workers pool
	cursor, err := p.Go(context.Background())
	if err != nil {
		panic(err)
	}

	// send some records in
	go func() {
		p.Submit("rec1")
		p.Submit("rec2")
		p.Submit("rec3")
		p.Close() // all records sent
	}()

	// consume results
	recs, err := cursor.All(context.TODO())
	log.Printf("%+v, %v", recs, err)
}

// illustrates use of workers pool with all options
func ExampleWorkers_withOptions() {

	workerFn := func(ctx context.Context, inpRec any, sender SenderFn, store WorkerStore) error {
		v, ok := inpRec.(string)
		if !ok {
			return errors.New("incorrect input type")
		}
		// do something with v
		res := strings.ToUpper(v)

		// update metrics
		m := Metrics(ctx)
		m.Inc("count")

		// send response
		return sender(res)
	}

	// create workers pool with chunks and batch mode. ChunkFn used to detect worker and guaranteed to send same chunk
	// to the same worker. This is important for stateful workers. Batch sets the size of internal buffer collecting records
	// internally before sending them to worker.
	p := New(8, workerFn, Batch(10), ResChanSize(5), WorkerChanSize(2), ChunkFn(func(val any) string {
		v := val.(string)
		return v[:4] // chunks by 4chars prefix
	}))

	cursor, err := p.Go(context.Background())
	if err != nil {
		panic(err)
	}
	// send some records in
	go func() {
		p.Submit("rec1")
		p.Submit("rec2")
		p.Submit("rec3")
		p.Close() // all records sent
	}()

	// consume results in streaming mode
	var v string
	for cursor.Next(context.TODO(), &v) {
		log.Printf("%s", v)
	}

	// show metrics
	log.Printf("metrics: %s", p.Metrics())
}
