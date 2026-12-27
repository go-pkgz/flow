---
worth: later
where: flow.go:FanOut
added: 2026-12-26
---
# Wait hangs if a wrapper detaches the context of FanOut and the source is idle

`Wait` never returns if a wrapper calls `FanOut` with `context.WithoutCancel(ctx)`, all its handlers end and the
source stays open without sending anything.

`Wait` waits for the copying of records to end. The copying stops when the source is closed or its context is
canceled, and the end of the flow doesn't cancel a detached context. Stopping it once all functions of the flow have
ended should fix it. Stopping it when the handlers of `FanOut` end is too early, because the source may still send
records that fit into their buffers.

Seen while reviewing https://github.com/go-pkgz/flow/pull/20, which didn't cause it.
