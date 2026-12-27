---
worth: later
where: flow.go:FanOut
added: 2026-12-26
---
# FanOut blocks Add when a handler reads its input while it is created

`Add` never returns if a handler of `FanOut` reads its input right in the handler function, before it returns the
runnable one. This happens even with a source that is already filled and closed. `Parallel` supports such handlers.

`FanOut` calls all handlers first and starts to copy the records to their channels after that, so the first read
waits forever. `Parallel` starts the copying before it creates the workers.

Starting `distribute` before the handlers are called should be enough for a handler that reads one record. It is not
enough for one that reads more: the channel of the second handler fills up (one record by default) before that handler
is called, and the copying blocks on it. Not tried yet.

Reproduced with `f.FanOut(h, h)`, where `h` reads one record and returns a closed channel, and an `Input` with one
record that is closed. Seen while reviewing https://github.com/go-pkgz/flow/pull/20, which didn't cause it.
