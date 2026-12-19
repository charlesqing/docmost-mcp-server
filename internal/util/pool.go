package util

import (
	"encoding/json"
	"sync"
	"time"
)

func jsonMarshal(v any) ([]byte, error)  { return json.Marshal(v) }
func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func nowMillis() int64 { return time.Now().UnixMilli() }

// Pooled runs fn over indexes [0,count) with bounded concurrency, preserving
// deterministic index semantics (each task owns its slot). First error is
// returned after all in-flight tasks finish.
func Pooled(n, count int, fn func(i int) error) error {
	if n < 1 {
		n = 1
	}
	if count == 0 {
		return nil
	}
	if n > count {
		n = count
	}
	var wg sync.WaitGroup
	errCh := make(chan error, count)
	next := make(chan int)
	worker := func() {
		defer wg.Done()
		for i := range next {
			if err := fn(i); err != nil {
				errCh <- err
			}
		}
	}
	for w := 0; w < n; w++ {
		wg.Add(1)
		go worker()
	}
	go func() {
		defer close(next)
		for i := 0; i < count; i++ {
			next <- i
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return err
		}
	}
	return nil
}

// DeepCopyJSON deep-copies arbitrary JSON-decoded data (TS structuredClone).
func DeepCopyJSON(v any) any {
	b, err := jsonMarshal(v)
	if err != nil {
		return v
	}
	var out any
	if err := jsonUnmarshal(b, &out); err != nil {
		return v
	}
	return out
}
