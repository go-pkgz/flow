---
worth: later
where: flow.go:Parallel
added: 2026-12-25
---
# the function of Parallel can return before its workers

The function that `Parallel` returns ends when the outputs of all workers are closed and merged. A worker may close its
output early and go on reading. A wrapper that cancels its context or releases resources after this function returns
then cuts the work of that worker: with `Parallel(4, FanOut(sink, sink))` in a wrapper with a timeout, 16 of 200
records were received, and `Wait` returned `context canceled`.

`FanOut` waits for its handlers since https://github.com/go-pkgz/flow/pull/14, and the same wait would fix `Parallel`.
