---
worth: maybe
where: flow.go:merge
added: 2026-12-27
---
# Parallel and FanOut can end before their workers and report no error for a cancellation

The function of `Parallel` or `FanOut` returns once the outputs are merged, but a worker can close its output and go on
reading. A wrapper that cancels its context on return can then cut the input of such a worker or stop it. `Wait`
still waits for all workers that returned a function.

If the workers return nil on a cancellation, or the source closes its channel because of it, `Wait` can return nil although
records are missing. It returns an error only if a handler, the source or the merging of the outputs reports one.

Both were changed after v1.3.5 and taken back:

- waiting for the workers hangs if they wait for the wrapper to cancel. The stage can't tell these two cases apart
- returning the error of the context reports a cancellation that came after the last record, and a timeout inside
  `FanOut` then stops the whole flow

Undecided: whether a stage should promise either of these at all.
