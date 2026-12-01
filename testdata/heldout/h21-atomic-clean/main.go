package main

import (
	"sync"
	"sync/atomic"
)

var n int64

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			atomic.AddInt64(&n, 1)
		}()
	}
	wg.Wait()
	_ = atomic.LoadInt64(&n)
}
