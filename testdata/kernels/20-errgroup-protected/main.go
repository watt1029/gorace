package main

import (
	"sync"

	"golang.org/x/sync/errgroup"
)

var (
	mu      sync.Mutex
	counter int
)

func main() {
	var g errgroup.Group
	for i := 0; i < 2; i++ {
		g.Go(func() error {
			mu.Lock()
			counter++
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
}

