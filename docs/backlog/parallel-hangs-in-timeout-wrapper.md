---
worth: yes
where: flow.go:merge
added: 2026-12-26
---
# Parallel hangs in a timeout wrapper when the source is idle

`Wait` never returns if `Parallel` with two or more workers sits inside a handler that sets a timeout, the source is
idle, and the workers read with a plain `for e := range in` and keep their outputs open until the loop ends. `FanOut`
in the same place returns the timeout error.

The workers wait for the source to close their input, `merge` waits for the workers to close their outputs, and the
source waits for the flow to be canceled. Only the error of `Parallel` can cancel it, and `Parallel` returns no error
before `merge` ends.

c3c25ee fixed this for workers that stop on `ctx.Done()` and return nil, but not for workers that watch only their
input. `merge` checks the context when it sends a record, not when it waits for one, so a fix probably belongs there.
Not tried yet.

Seen while reviewing https://github.com/go-pkgz/flow/pull/20, which changes `merge` too, so fix it after that is merged.
