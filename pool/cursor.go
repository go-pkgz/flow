package pool

import (
	"context"
	"errors"
	"fmt"
	"reflect"
)

// Cursor provides synchronous access to async data from pool's response channel
type Cursor struct {
	ch   chan any
	errs *errStore // errors of the pool
	err  error
}

// Next returns next result from the cursor, ok = false on completion.
// For a nil result, Next sets the value pointed to by v to its zero value. Read into *any to distinguish nil
// from an empty string. A result that can't be assigned to v is dropped, with ok = false and the error in Err.
// The pool keeps running then, so read on or cancel the context passed to Go to release its workers.
// Any error saved internally and can be returned by Err call
func (c *Cursor) Next(ctx context.Context, v any) bool {
	select {
	case val, ok := <-c.ch:
		if err := c.errs.get(); err != nil {
			c.err = err
		}
		if !ok {
			return false
		}

		rv := reflect.ValueOf(v)
		if rv.Kind() != reflect.Pointer || rv.IsNil() {
			c.err = errors.New("value type is not pointer")
			return false
		}
		dstValue := reflect.Indirect(rv)
		if val == nil {
			dstValue.SetZero() // reflect has no value for nil, Set would panic
			return true
		}
		srcValue := reflect.ValueOf(val)
		if !srcValue.Type().AssignableTo(dstValue.Type()) {
			c.err = fmt.Errorf("can't store result of type %s in %s", srcValue.Type(), dstValue.Type())
			return false
		}
		dstValue.Set(srcValue)
		return ok
	case <-ctx.Done():
		c.err = ctx.Err()
		return false
	}
}

// All gets all data from the cursor
func (c *Cursor) All(ctx context.Context) (res []any, err error) {
	var v any
	for c.Next(ctx, &v) {
		res = append(res, v)
	}
	return res, c.err
}

// Err returns error collected by Next
func (c *Cursor) Err() error { return c.err }
