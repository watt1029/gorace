package main

import "sync"

var (
	mu    sync.Mutex
	cond  = sync.NewCond(&mu)
	count int
)

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			count++
			cond.Signal()
			mu.Unlock()
		}()
	}
	wg.Wait()
	mu.Lock()
	_ = count
	mu.Unlock()
}
