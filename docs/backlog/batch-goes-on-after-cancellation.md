---
worth: later
where: pool/pool.go:runBatch
added: 2026-12-25
---
# a worker goes through the rest of its batch after a cancellation

With `Batch`, a worker calls the worker function for every record of a batch it has already received, also after its
context was canceled by the caller or by an error of another worker. `flush` does the same with the last, partial
batch. The function gets the canceled context, so one that checks it fails or returns at once. One that ignores it
still does its work for the rest of the batch after the pool has failed. With `WorkerChanSize`, it can also go through
batches queued before the cancellation, because `select` picks at random when both are ready.

The fix is to check the worker context before each record in `runBatch` and return its error.
