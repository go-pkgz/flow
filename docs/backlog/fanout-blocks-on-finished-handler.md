---
worth: maybe
where: flow.go:FanOut
added: 2026-12-25
---
# FanOut hangs when one handler stops reading before the others

`FanOut` sends every record to all handlers in turn. If one handler returns nil before the end of its input, its
channel fills up (one record by default) and the next send blocks. The other handlers then wait for records and for
the end of their input, no error cancels the flow, and `Wait` never returns.

Seen with a handler that reads one record and returns, next to one that drains its input. A `Parallel` or `FanOut` with a
timeout inside another `FanOut` can do the same: if its workers end on the timeout, or the copying of the inner `FanOut`
does, it returns nil and stops reading. Seen with 20 records.

Undecided: whether a handler may stop reading at all. If it may, `FanOut` has to stop sending to a handler once its
function has returned. If not, the docs should say that a handler has to drain its input.
