package pool

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCursor_Next(t *testing.T) {

	type structExample struct {
		k1 int
		k2 string
		k3 []bool
	}

	c := Cursor{ch: make(chan any, 4), errs: &errStore{}}

	c.ch <- "12345"
	c.ch <- "abc"
	c.ch <- 1234.567
	c.ch <- structExample{k1: 12, k2: "abcd", k3: []bool{true, false}}
	close(c.ch)

	var s string
	next := c.Next(context.Background(), &s)
	assert.True(t, next)
	assert.Equal(t, "12345", s)

	next = c.Next(context.Background(), &s)
	assert.True(t, next)
	assert.Equal(t, "abc", s)

	var f float64
	next = c.Next(context.Background(), &f)
	assert.True(t, next)
	assert.Equal(t, 1234.567, f)

	var ss structExample
	next = c.Next(context.Background(), &ss)
	assert.True(t, next)
	assert.Equal(t, structExample{k1: 12, k2: "abcd", k3: []bool{true, false}}, ss)

	next = c.Next(context.Background(), nil)
	assert.False(t, next)
}

func TestCursor_NilResult(t *testing.T) {
	c := Cursor{ch: make(chan any, 5), errs: &errStore{}}
	for _, v := range []any{"12345", nil, nil, "abc", nil} {
		c.ch <- v
	}
	close(c.ch)

	var s string
	require.True(t, c.Next(context.Background(), &s))
	assert.Equal(t, "12345", s)
	require.True(t, c.Next(context.Background(), &s))
	assert.Empty(t, s)

	res, err := c.All(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []any{nil, "abc", nil}, res)
}

func TestCursor_TypeMismatch(t *testing.T) {
	c := Cursor{ch: make(chan any, 2), errs: &errStore{}}
	c.ch <- 1234.567
	c.ch <- "abc"
	close(c.ch)

	s := "unchanged"
	require.False(t, c.Next(context.Background(), &s))
	require.EqualError(t, c.Err(), "can't store result of type float64 in string")
	assert.Equal(t, "unchanged", s)

	require.True(t, c.Next(context.Background(), &s))
	assert.Equal(t, "abc", s)
}

func TestCursor_All(t *testing.T) {
	c := Cursor{ch: make(chan any, 3), errs: &errStore{}}

	c.ch <- "12345"
	c.ch <- "abc"
	c.ch <- "xyz 0987"
	close(c.ch)

	res, err := c.All(context.Background())
	require.NoError(t, err)
	assert.Len(t, res, 3)

	res, err = c.All(context.Background())
	require.NoError(t, err)
	assert.Len(t, res, 0)
}

func TestCursor_AllWithError(t *testing.T) {
	c := Cursor{ch: make(chan any, 3), errs: &errStore{}}

	c.ch <- "12345"
	c.errs.set(errors.New("failed"))
	c.ch <- "xyz 0987"
	close(c.ch)

	res, err := c.All(context.Background())
	require.EqualError(t, err, "failed")
	assert.Len(t, res, 2)

	res, err = c.All(context.Background())
	require.EqualError(t, err, "failed")
	assert.Len(t, res, 0)
}
