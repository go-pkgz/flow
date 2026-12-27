---
worth: later
where: flow.go:FanOut
added: 2026-12-26
---
# Wait hangs if a wrapper detaches the context of FanOut and the source is idle

`Wait` never returns if a wrapper calls `FanOut` with `context.WithoutCancel(ctx)`, all its handlers end and the
source stays open without sending anything.

`Wait` waits for the copying of records to end. The copying stops when the source is closed or its context is
canceled, and the end of the flow doesn't cancel a detached context. `Parallel` has its own context for the copying
and cancels it when its workers have ended, see `TestFlowParallelStopsReadingWithDetachedWrapper`. The same in
`FanOut` should fix it. Not tried yet.

Seen while reviewing https://github.com/go-pkgz/flow/pull/20, which didn't cause it.
