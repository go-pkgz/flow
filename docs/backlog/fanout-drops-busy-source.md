---
worth: maybe
where: flow.go:FanOut
added: 2026-12-27
---
# FanOut stops reading a source that is still sending after a cancellation or a timeout

The goroutine that copies the records ends when `Send` to a handler fails, and nobody reads the source after that. A
source with more records blocks, and `Wait` never returns. v1.3.5 has the same problem. Two ways to get there:

- a wrapper with a timeout around `FanOut`, with handlers that send nothing. They get a closed input and return nil, so
  nothing cancels the flow, and even a source that sends with the context blocks. Seen with 40 records
- the flow is canceled while the stage before `FanOut` sends with a plain `out <- v`. Seen with 1000 records. One last
  record is enough if the record before it is still being sent to a handler

If the failed send was for the last record, `Wait` can return nil although a handler didn't get it, see
`canceled-stage-returns-early.md`.

`Parallel` finishes in both cases if its workers range over the input, they read the source to the end. If they end on the
timeout and return nil, it hangs as well.

Between #14 and the return to v1.3.5 the first case ended with `context deadline exceeded`, because `FanOut` returned the
error of the context. That error also reported cancellations that came after the last record.

Reading the source to the end in the background is not enough: inside `Parallel` it takes records from the other workers,
see what was tried in `idle-input-hangs-wait.md`.
