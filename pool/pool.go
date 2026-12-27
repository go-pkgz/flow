// Package pool implements simplified, single-stage flow.
//
// By default it runs with non-buffered channels and randomly distributed pool, i.e. incoming records send to one of
// the workers randomly. User creates pool.Workers with New, activates it by calling Go, submits input data via Submit. Go method
// returns Cursor allowing retrieval of results one-by-one (with cursor.Next) or reading them all with cursor.All method.
// Both cursor operation can be blocked as they read from the internal channel.
//
// After all inputs submitted user should call Close to indicate the completion.
//
// User may define ChunkFn returning key portion of the record and in this case record will be send to workers based on this key.
// The identical keys guaranteed to be send to the same worker. Such mode needed for stateful flows where each set of input
// records has to be processed sequentially and some state should be kept. Each worker gets an independent WorkerStore to keep
// some worker-local data.
//
// The actual worker function WorkerFn provided by user and will be executed by pool's goroutines.
// The worker will get an input record dispatched by the pool and could publish the result via SenderFn.
//
// Batch option sets size of internal buffer to minimize channel sends. Batch collects incoming records per worker and send
// them in as a slice.
//
// Error handling by default terminates the pool on the first error, unless ContinueOnError requested.
//
// Metrics can be retrieved and updated by user to keep some counters associated with any names.
//
// Workers pool should not be reused and can be activated only once. Thread safe, no additional locking needed.
package pool

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand"
	"sync"

	"github.com/go-pkgz/flow"
	"golang.org/x/sync/errgroup"
)

// Workers is a simple case of flow with a single stage only.
type Workers struct {
	poolSize  int // number of workers (goroutines)
	batchSize int // size of batch send to workers

	chunkFn         func(any) string
	resChanSize     int        // size of responses channel
	workerChanSize  int        // size of worker channels
	workerFn        WorkerFn   // worker function
	completeFn      CompleteFn // completion callback function
	continueOnError bool       // don't terminate on first error

	store []WorkerStore // workers store, per worker ID

	buf       [][]any
	bufLock   []sync.Mutex // guards buf, per worker ID
	workersCh []chan []any
	abortCh   chan struct{} // closed on pool termination, releases blocked submits
	ctx       context.Context
	eg        *errgroup.Group

	respCh chan any  // results from workers, set by Go
	errs   *errStore // the last error, for the cursor
}

// errStore keeps the last error of the pool for the cursor. Errors don't go to the results channel,
// because a worker would wait there forever if nobody reads it any more, i.e. after a cancellation.
type errStore struct {
	lock sync.Mutex
	err  error
}

func (s *errStore) set(err error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.err = err
}

func (s *errStore) get() error {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.err
}

// WorkerStore defines interface for per-worker storage
type WorkerStore interface {
	Set(key string, val any)
	Get(key string) (any, bool)
	GetInt(key string) int
	GetFloat(key string) float64
	GetString(key string) string
	GetBool(key string) bool
	Keys() []string
	Delete(key string)
}

type contextKey string

const widContextKey contextKey = "worker-id"

// WorkerFn processes input record inpRec and optionally sends results to sender func
type WorkerFn func(ctx context.Context, inpRec any, sender SenderFn, store WorkerStore) error

// SenderFn func called by worker code to publish results
type SenderFn func(val any) error

// CompleteFn called for each worker after its input channel closed and drained, with the store of this worker
type CompleteFn func(ctx context.Context, store WorkerStore) error

// New creates worker pool, can be activated once
func New(poolSize int, workerFn WorkerFn, options ...Option) *Workers {

	if poolSize < 1 {
		poolSize = 1
	}

	res := Workers{
		poolSize:       poolSize,
		workersCh:      make([]chan []any, poolSize),
		buf:            make([][]any, poolSize),
		bufLock:        make([]sync.Mutex, poolSize),
		abortCh:        make(chan struct{}),
		store:          make([]WorkerStore, poolSize),
		workerFn:       workerFn,
		completeFn:     nil,
		chunkFn:        nil,
		batchSize:      1,
		resChanSize:    0,
		workerChanSize: 0,
	}

	// apply options
	for _, opt := range options {
		opt(&res)
	}

	// initialize workers channels and batch buffers
	for id := 0; id < poolSize; id++ {
		res.workersCh[id] = make(chan []any, res.workerChanSize)
		if res.batchSize > 1 {
			res.buf[id] = make([]any, 0, min(poolSize, res.batchSize))
		}
		res.store[id] = NewLocalStore()
	}

	return &res
}

// Submit record to pool, can be blocked until the record accepted by a worker or the pool terminated.
// Submits after termination, i.e. after a worker failed or the context canceled, don't block and the
// records may be dropped as the workers are shutting down.
func (p *Workers) Submit(v any) {

	// randomize distribution by default
	id := rand.Intn(p.poolSize) //nolint gosec
	if p.chunkFn != nil {
		// chunked distribution
		id = int(crc32.ChecksumIEEE([]byte(p.chunkFn(v))) % uint32(p.poolSize)) //nolint:gosec // no risk of overflow
	}

	if p.batchSize <= 1 {
		// skip all buffering if batch size is 1 or less
		p.send(id, append([]any{}, v))
		return
	}

	p.bufLock[id].Lock() // batch buffer shared by all submitting goroutines
	defer p.bufLock[id].Unlock()

	p.buf[id] = append(p.buf[id], v) // add to batch buffer
	if len(p.buf[id]) >= p.batchSize {
		// commit copy to workers
		cp := make([]any, len(p.buf[id]))
		copy(cp, p.buf[id])
		p.send(id, cp)
		p.buf[id] = p.buf[id][:0] // reset size, keep capacity
	}
}

// send records to the worker with a given id, drops them if the pool terminated and nothing reads workers channels.
// Both cases can be ready on termination, i.e. a shutting down worker may still get the records.
func (p *Workers) send(id int, vals []any) {
	select {
	case p.workersCh[id] <- vals:
	case <-p.abortCh:
	}
}

// Go activates worker pool, closes result chan on completion
func (p *Workers) Go(ctx context.Context) (Cursor, error) {
	if p.ctx != nil {
		return Cursor{}, errors.New("workers poll already activated")
	}

	p.respCh = make(chan any, p.resChanSize)
	p.errs = &errStore{}
	p.ctx = context.WithValue(ctx, flow.MetricsContextKey, flow.NewMetrics())
	var egCtx context.Context
	p.eg, egCtx = errgroup.WithContext(p.ctx)

	for id := range p.poolSize {
		p.eg.Go(func() error { return p.runWorker(egCtx, id) })
	}

	go func() {
		// release submits blocked on workers channels as soon as the pool terminated
		<-egCtx.Done()
		close(p.abortCh)
	}()

	go func() {
		// wait for completion and close the response channel
		if err := p.eg.Wait(); err != nil {
			p.errs.set(err)
		}
		close(p.respCh)
	}()

	return Cursor{ch: p.respCh, errs: p.errs}, nil
}

// Metrics returns all user-defined counters from context.
func (p *Workers) Metrics() *flow.Metrics {
	return Metrics(p.ctx)
}

func (p *Workers) runWorker(ctx context.Context, id int) error {
	ctx = context.WithValue(ctx, widContextKey, id)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case batch, ok := <-p.workersCh[id]:
			if !ok {
				return p.flush(ctx, id)
			}
			if err := p.runBatch(ctx, id, batch, ""); err != nil {
				return err
			}
		}
	}
}

func (p *Workers) runBatch(ctx context.Context, id int, batch []any, where string) error {
	out := p.respCh
	send := func(v any) error { return flow.Send(ctx, out, v) }
	for _, v := range batch {
		if err := ctx.Err(); err != nil { // can be canceled in the middle of a batch, or before the worker takes it
			return err
		}
		if err := p.workerFn(ctx, v, send, p.store[id]); err != nil {
			err = fmt.Errorf("worker %d failed%s: %w", id, where, err)
			if !p.continueOnError {
				return err
			}
			p.errs.set(err) // only the cursor reports record errors in continue mode
		}
	}
	return nil
}

// flush processes the last partial batch before calling the worker's completion function.
func (p *Workers) flush(ctx context.Context, id int) error {
	if err := p.runBatch(ctx, id, p.buf[id], " in flush"); err != nil {
		return err
	}
	p.buf[id] = p.buf[id][:0]

	if err := ctx.Err(); err != nil || p.completeFn == nil { // closed input can win the select over cancellation
		return err
	}
	err := p.completeFn(ctx, p.store[id])
	if err == nil {
		return nil
	}
	err = fmt.Errorf("complete func for %d failed: %w", id, err)
	if p.continueOnError {
		p.errs.set(err)
		if ctx.Err() == nil {
			return nil
		}
	}
	return err
}

// Close pool. Has to be called by producer as the indication of "all records submitted".
// after this call poll can't be reused.
func (p *Workers) Close() {
	for _, ch := range p.workersCh {
		close(ch)
	}
}

// Wait till workers completed and result channel closed. This can be used instead of the cursor
// in case if the result channel can be ignored and the goal is to wait for the completion.
// Responses are drained and discarded, i.e. Wait and the cursor are mutually exclusive.
func (p *Workers) Wait(ctx context.Context) error {
	if p.eg == nil {
		return errors.New("workers poll not activated")
	}

	for {
		select {
		case _, ok := <-p.respCh:
			if !ok { // response channel closed by the pool, all workers done
				return p.eg.Wait()
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Metrics return set of metrics from the context
func Metrics(ctx context.Context) *flow.Metrics {
	return flow.GetMetrics(ctx)
}

// WorkerID returns worker ID from the context
func WorkerID(ctx context.Context) int {
	id, _ := ctx.Value(widContextKey).(int)
	return id
}
