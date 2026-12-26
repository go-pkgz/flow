package pool

import (
	"sort"
)

type localStore struct {
	data map[string]any
}

// NewLocalStore makes map-based worker store
func NewLocalStore() WorkerStore {
	return &localStore{data: map[string]any{}}
}

// Set value for a given key
func (l *localStore) Set(key string, val any) {
	l.data[key] = val
}

// Get value for a given key
func (l *localStore) Get(key string) (any, bool) {
	val, ok := l.data[key]
	return val, ok
}

// GetInt value for a given key. If not found returns 0
func (l *localStore) GetInt(key string) int {
	val, _ := l.data[key].(int)
	return val
}

// GetFloat value for a given key. If not found returns 0
func (l *localStore) GetFloat(key string) float64 {
	val, _ := l.data[key].(float64)
	return val
}

// GetString value for a given key. If not found returns empty string
func (l *localStore) GetString(key string) string {
	val, _ := l.data[key].(string)
	return val
}

// GetBool value for a given key. If not found returns false
func (l *localStore) GetBool(key string) bool {
	val, _ := l.data[key].(bool)
	return val
}

// Keys returns list of all keys
func (l *localStore) Keys() []string {
	res := make([]string, 0, len(l.data))
	for k := range l.data {
		res = append(res, k)
	}
	sort.Strings(res)
	return res
}

// Delete key from the store
func (l *localStore) Delete(key string) {
	delete(l.data, key)
}
