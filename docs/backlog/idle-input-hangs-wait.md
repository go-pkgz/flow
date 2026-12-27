---
worth: yes
where: flow.go:FanOut
added: 2026-12-27
---
# Wait hangs after a cancellation or an error if the input of FanOut or Parallel stays open and idle

`Wait` never returns if a flow with `FanOut` or `Parallel` is canceled, or one of the handlers fails, while the source
is open and sends nothing. It needs handlers that read with a plain `for e := range in`. They wait for the end of the
input, and nothing closes it. v1.3.5 has the same problem.

The same happens when only a wrapper around the stage times out. Workers that range over the input don't see it. Workers
that watch the context and return nil end, but then the stage returns no error, so nothing cancels a source that waits for
the end of the flow, or one that has another record to send. With `Parallel`, a source that sends without an end hangs too
if the workers send nothing to their outputs.

If the flow is canceled and the handlers of `FanOut` watch the context, `Wait` returns, but the goroutine that copies the
records stays blocked until the source sends or is closed, and it can take a later record. For a first stage without
`Input` it stays forever.

`FanOut` can also stop reading a source that is still sending, see `fanout-drops-busy-source.md`.

A fix has to keep these flows working, each has a test:

- a stage before `Parallel` sends without the context and needs a reader after the cancellation. With `FanOut` only
  one record is sure to be taken, if the copying waits for the next one. It is not always delivered
- a wrapper cancels its context only after the function of the stage has returned
- a timeout inside `FanOut` must not cut the records that another handler produces on its own
- the reader cancels the flow after it got everything, and `Wait` returns no error

Tried and dropped:

- stopping to wait for the next record on a cancellation (#14, #20): the stage before it lost its reader
- closing the inputs of the handlers on a cancellation and reading the source on in the background: this takes records
  from other readers of the same channel. With `FanOut` inside `Parallel(2, ...)` and a timeout of one worker, 942 of
  1000 records were lost
