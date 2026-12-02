package main

import "sync"

type C struct{ n int }

func (c *C) Inc() { c.n++ }

var c C

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Inc()
		}()
	}
	wg.Wait()
	_ = c.n
}
